package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The owner-visible transport states of an answer already recorded for one ask round (decisionAnswerReceipt.Delivery).
// They are plain strings: application code adds no named primitive types (TestDomainLayers, app-named-primitive).
const (
	decisionAnswerPending = "pending"
	decisionAnswerSent    = "sent"
	decisionAnswerNone    = "none"
	decisionAnswerBlocked = "blocked"
)

// decisionAnswerReceipt is the durable outbox entry embedded in the answered ask. The ask round is its idempotency
// key. RelayText and Answer are kept so a manager restart retries exactly the words the owner approved, not a newly
// localized rendering of them.
type decisionAnswerReceipt struct {
	ExecutionMode    string `json:"execution_mode,omitempty"`
	SuccessorRuntime string `json:"successor_runtime,omitempty"`
	Choice           string `json:"choice"`
	Response         string `json:"response,omitempty"`
	RelayText        string `json:"relay_text"`
	Answer           string `json:"answer"`
	SourceReason     string `json:"source_reason,omitempty"`
	SourceMessage    string `json:"source_message,omitempty"`
	SourceMachine    string `json:"source_machine,omitempty"`
	SourceSession    string `json:"source_session,omitempty"`
	FeedItemID       string `json:"feed_item_id,omitempty"`
	Delivery         string `json:"delivery"`
	LastError        string `json:"last_error,omitempty"`
	// NeedsReconcile means the previous transport outcome may have reached the Agent. Replays must ask echo_status
	// before sending again; an unknown echo result leaves the answer pending rather than risking duplicate input.
	NeedsReconcile bool      `json:"needs_reconcile,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Attestation is the owner's acceptance/deployment confirmation bound to this round's snapshot (#33743).
	Attestation *assistantwire.TodoOwnerAttestation `json:"attestation,omitempty"`
}

// answerBlocked: a's recorded answer was refused by the Agent's computer before anything was typed (#25490).
func answerBlocked(a *acceptAsk) bool {
	return a.Answer != nil && a.Answer.Delivery == decisionAnswerBlocked
}

// answerRecorded refuses any other answer to a blocked round (#25534): only its recorded answer can be sent again.
type answerRecorded struct{ error }

func (e answerRecorded) Unwrap() error { return e.error }

func errAnswerRecorded(a *acceptAsk) error {
	return errRecordedChoice(a.Answer.Choice)
}

func errRecordedChoice(choice string) error {
	return answerRecorded{i18n.Err("assistant-reports.answer_recorded", i18n.Args{"answer": clip(oneLine(choice), 80)})}
}

// blockedDecisionAnswer is round asked of task id when its recorded answer is blocked, else nil.
func (s *Service) blockedDecisionAnswer(ctx context.Context, id, asked string) (*acceptAsk, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil || !answerBlocked(a) {
		return nil, err
	}
	return a, nil
}

// handBlockedAnswer is Don't handle on a blocked round (#25534): the supervisor passes its recorded answer on, as one
// no Agent could take (delivered none), and the round leaves the owner's asks. errAskStale once it is not blocked.
func (s *Service) handBlockedAnswer(ctx context.Context, id, asked string) (acceptResult, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil || !s.beginDecisionAnswerSend(decisionAnswerSendKey(id, at)) {
		return acceptResult{}, errAskStale // a resend of it is on its way
	}
	defer s.endDecisionAnswerSend(decisionAnswerSendKey(id, at))
	a, err := s.blockedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, cmp.Or(err, errAskStale)
	}
	receipt := *a.Answer
	receipt.Delivery = decisionAnswerNone
	if err := s.updateDecisionAnswerDelivery(ctx, id, a.AskedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	s.handUndeliveredDecision(ctx, id, a.AskedAt, receipt.Choice, receipt.LastError)
	return acceptResult{taken: true, undelivered: errors.New(receipt.LastError)}, nil
}

func decisionReceiptKey(askedAt time.Time) string {
	return "todo:decision@" + askedAt.UTC().Format(timeKeyLayout)
}

func decisionAnswerResult(a *acceptAsk) acceptResult {
	if a == nil || a.Answer == nil {
		return acceptResult{}
	}
	result := acceptResult{taken: true}
	switch a.Answer.Delivery {
	case decisionAnswerPending:
		result.delivery = "pending"
	case decisionAnswerBlocked, decisionAnswerNone:
		result.delivery = a.Answer.Delivery
		if a.Answer.LastError != "" {
			result.undelivered = errors.New(a.Answer.LastError)
		}
	}
	return result
}

// storedDecisionAnswer returns the receipt for asked, even though the round is no longer open. A matching round with
// no receipt is an old answer and keeps the legacy already-handled behavior.
func (s *Service) storedDecisionAnswer(ctx context.Context, id, asked string) (*acceptAsk, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil {
		return nil, nil
	}
	a, readable, ok := s.askCopyReadable(id)
	if !readable {
		return nil, errAcceptStore
	}
	if !ok || a.Answer == nil || !a.AskedAt.Equal(at) {
		return nil, nil
	}
	// Older builds could pair the first choice with a second request's payload.
	// Refuse the pair before either a resend or an echo check can settle it.
	if a.Answer.Choice != cmp.Or(a.Answer.Answer, strings.TrimSpace(a.Answer.RelayText)) {
		return &a, errAnswerRecorded(&a)
	}
	return &a, nil
}

func (s *Service) replayDecisionAnswer(ctx context.Context, id, asked, choice string) (acceptResult, bool, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil {
		return acceptResult{}, a != nil, err
	}
	if a == nil {
		return acceptResult{}, false, nil
	}
	if choice == "" {
		choice = a.Recommend // the one-click accept omits option and means this round's recommendation
	}
	if err := permconfirm.CheckReplayExecutionMode(ctx, a.Answer.ExecutionMode); err != nil {
		return acceptResult{}, true, err
	}
	if a.Answer.Choice != choice && answerBlocked(a) {
		return acceptResult{}, true, errAnswerRecorded(a)
	} else if a.Answer.Choice != choice {
		return acceptResult{}, true, errDecisionOption
	}
	if a.Answer.Delivery == decisionAnswerPending || a.Answer.Delivery == decisionAnswerBlocked {
		if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
			return acceptResult{}, true, err
		}
		if s.beginDecisionAnswerSend(decisionAnswerSendKey(id, a.AskedAt)) {
			defer s.endDecisionAnswerSend(decisionAnswerSendKey(id, a.AskedAt))
			if a.Answer.NeedsReconcile {
				seen, unknown, reconcileErr := s.decisionAnswerEcho(ctx, id, a)
				if reconcileErr != nil {
					return acceptResult{}, true, reconcileErr
				}
				if seen {
					receipt := *a.Answer
					receipt.Delivery, receipt.NeedsReconcile, receipt.LastError = decisionAnswerSent, false, ""
					if err := s.updateDecisionAnswerDelivery(ctx, id, a.AskedAt, receipt); err != nil {
						return acceptResult{}, true, err
					}
					return acceptSucceeded(), true, nil
				}
				if unknown {
					return decisionAnswerResult(a), true, nil
				}
			}
			result, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
			return result, true, err
		}
	}
	return decisionAnswerResult(a), true, nil
}

// Callers that do not write a receipt cannot safely finish an interrupted answer.
func (s *Service) requireUnrecordedDecision(ctx context.Context, id string, at time.Time) error {
	st := s.todoDB()
	if st == nil {
		return nil
	}
	rows, err := st.ListTodoDecisions(ctx, id, true)
	if err != nil {
		return fmt.Errorf("%w: %w", errAcceptStore, err)
	}
	key := decisionReceiptKey(at)
	for _, row := range rows {
		if row.AskID == key {
			return errRecordedChoice(row.Choice)
		}
	}
	return nil
}

// Store the pending answer before exposing it to replay or to any recipient.
func (s *Service) saveAnsweredDecision(ctx context.Context, at time.Time, row db.TodoDecisionRow, receipt *decisionAnswerReceipt) (acceptAsk, db.TodoDecisionRow, bool, error) {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return acceptAsk{}, row, false, errAcceptStore
	}
	cur := b.asks[row.TodoID]
	if cur == nil || !cur.AskedAt.Equal(at) || !cur.AcceptedAt.IsZero() {
		return acceptAsk{}, row, false, errAskStale
	}
	next := *cur
	next.AcceptedAt, next.Chosen, next.OptionTaken = row.CreatedAt, row.Choice, receipt.Answer != ""
	next.Response, next.TextDelivery, next.Answer, next.prepared = "", "", receipt, nil
	st, first := s.todoDB(), true
	var err error
	if atomic, ok := st.(interface {
		CommitTodoDecisionAnswer(context.Context, db.TodoDecisionRow, any) (db.TodoDecisionRow, bool, error)
	}); ok {
		row, first, err = atomic.CommitTodoDecisionAnswer(ctx, row, &next)
		if errors.Is(err, db.ErrDecisionRecorded) {
			return acceptAsk{}, row, false, errRecordedChoice(row.Choice)
		}
		if errors.Is(err, db.ErrTodoStateConflict) {
			return acceptAsk{}, row, false, errAskStale
		}
		if errors.Is(err, db.ErrTodoNotFound) {
			return acceptAsk{}, row, false, err
		}
	} else {
		// In-memory stores lack transactions. Never continue after an unconfirmed insert.
		if st != nil {
			if first, err = st.InsertTodoDecision(ctx, row); err != nil || !first {
				return acceptAsk{}, row, false, cmp.Or(err, errAcceptStore)
			}
		}
		b.asks[row.TodoID] = &next
		err = s.saveAcceptErrLocked(ctx)
		b.asks[row.TodoID] = cur
	}
	if err != nil {
		s.logf("task %s: save answered decision: %v", row.TodoID, err)
		return acceptAsk{}, row, false, fmt.Errorf("%w: %w", errAcceptStore, err)
	}
	b.asks[row.TodoID] = &next
	return next, row, first, nil
}

type supervisorDecisionSettlementKey struct{}

func withSupervisorDecisionSettlement(ctx context.Context) context.Context {
	return context.WithValue(ctx, supervisorDecisionSettlementKey{}, true)
}

func supervisorDecisionSettlement(ctx context.Context) bool {
	ok, _ := ctx.Value(supervisorDecisionSettlementKey{}).(bool)
	return ok
}

func (s *Service) takeRecordedDecisionAnswer(ctx context.Context, id string, t Todo, a *acceptAsk, row db.TodoDecisionRow, relayText, answer string) (acceptResult, string, error) {
	// Perform the potentially slow Agent lookup before committing, then re-read the round: the owner may have closed
	// or reopened the to-do while the lookup was in flight, so a stale answer is not inserted and only then refused.
	s.taskAgents(ctx, t)
	cur, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, "", db.ErrTodoNotFound
	}
	if acceptAskStale(a, cur) || cur.DoneAt != nil && cur.DoneBy != db.DoneByAuto && cur.DoneBy != db.DoneByReview {
		return acceptResult{}, "", db.ErrTodoCompleted
	}
	if index := slices.IndexFunc(a.Options, func(option DecisionOption) bool { return answer == option.Label }); answer != "" && index >= 0 {
		if a.Options[index].ExecutionPermission != nil && ctx.Value(ownerDecisionCardKey{}) == true {
			var err error
			ctx, err = s.checkExecutionMode(ctx, cur, a, index)
			if err != nil {
				return acceptResult{}, "", err
			}
		}
		row = ownerDecisionProvenance(ctx, cur, *a, a.Options[index], row)
	}
	if err := permconfirm.CheckReplayExecutionMode(ctx, row.ExecutionMode); err != nil {
		return acceptResult{}, "", err
	}
	askID := decisionReceiptKey(a.AskedAt)
	at := decisionNow()
	if row.ID == "" {
		row.ID = "dec_" + randomHex(8)
	}
	row.TodoID, row.CreatedAt, row.AskID = id, at, askID
	if row.SourceMessage == "" {
		row.SourceMessage = askID
	}
	receipt := &decisionAnswerReceipt{Choice: row.Choice, RelayText: relayText, Answer: answer, ExecutionMode: row.ExecutionMode,
		SourceReason: row.Reason, SourceMessage: row.SourceMessage, SourceMachine: row.SourceMachine, SourceSession: row.SourceSession,
		Delivery: decisionAnswerPending, UpdatedAt: at, Attestation: s.attestationForAnswer(ctx, cur, a, answer, row.ID)}
	receipt.SuccessorRuntime, _ = ctx.Value(successorRuntimeKey{}).(string)
	// Reserve before the receipt becomes visible to a sweep or a retry.
	key := decisionAnswerSendKey(id, a.AskedAt)
	if !s.beginDecisionAnswerSend(key) {
		return acceptResult{}, "", errAskStale
	}
	defer s.endDecisionAnswerSend(key)
	recorded, row, first, err := s.saveAnsweredDecision(ctx, a.AskedAt, row, receipt)
	if err != nil {
		return acceptResult{}, "", err
	}
	if first && s.todoDB() != nil {
		s.decisionInserted(ctx, row)
	}
	s.askChanged(ctx)
	s.todoPushOver(id)
	s.updateAskCards(ctx, id, recorded)
	if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
		return acceptResult{}, "", err
	}
	if first {
		s.ownerDecided(id, row.ID, a.WhyOwner)
		s.decisionsChanged(ctx, id, at)
	}
	result, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
	return result, row.ID, err
}

func (s *Service) takeRecordedRecommendation(ctx context.Context, id string, t Todo, a *acceptAsk, row db.TodoDecisionRow, msg string) (acceptResult, error) {
	result, decisionID, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, msg, a.Recommend)
	if err == nil {
		if idx := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); idx >= 0 {
			s.issueCompositeOneShot(ctx, t, a, idx, decisionID)
		}
	}
	return result, err
}

// deliverDecisionAnswerOnce performs the request's first attempt and translates every outcome into a recorded
// receipt. Only supervision/check state errors return an error; transport failures never undo the answer.
func (s *Service) deliverDecisionAnswerOnce(ctx context.Context, id string, askedAt time.Time) (acceptResult, error) {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || a.Answer == nil {
		return acceptResult{}, cmp.Or(err, errAskStale)
	}
	if a.Answer.Delivery != decisionAnswerPending && !answerBlocked(a) {
		return decisionAnswerResult(a), nil // another attempt finished before we acquired the send lock
	}
	t, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, db.ErrTodoNotFound
	}
	receipt := *a.Answer
	if receipt.Attestation != nil { // acceptance attestation feeds the gate, not the worker (#33743)
		return s.finishAcceptanceAttestation(ctx, id, askedAt, a, receipt)
	}
	sendCtx := withTaskDecisionSend(ctx, a.AskedAt)
	// Only the original recorded answer selects a successor, even on a later retry.
	sendCtx = context.WithValue(sendCtx, successorRuntimeKey{}, receipt.SuccessorRuntime)
	var item FeedItem
	var sendErr error
	if receipt.Answer == "" {
		item, sendErr = s.routeToTaskChecked(sendCtx, t.Origin, id, receipt.RelayText, func(cur Todo) bool {
			return cur.DoneAt == nil && !acceptAskStale(a, cur)
		})
	} else {
		item, sendErr = s.relayToTask(sendCtx, t.Origin, id, receipt.RelayText, receipt.Answer, func(cur Todo) bool {
			return cur.DoneAt == nil && !acceptAskStale(a, cur)
		})
	}
	if sendErr == nil || writeDelivered(sendErr) == "yes" {
		if sendErr != nil {
			s.logf("task %s: conclusion to agent after recorded answer: %v", id, sendErr)
		}
		receipt.Delivery, receipt.NeedsReconcile, receipt.LastError, receipt.FeedItemID = decisionAnswerSent, false, "", item.ID
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		return acceptSucceeded(), nil
	}
	s.logf("task %s: conclusion to agent after recorded answer: %v", id, sendErr)
	if decisionWaitsForSupervisor(sendErr) {
		result, err := s.decisionNotDelivered(ctx, id, askedAt, receipt.Choice, sendErr)
		if err != nil {
			return acceptResult{}, err
		}
		receipt.Delivery = decisionAnswerNone
		receipt.LastError = decisionNotDeliveredReason(result.undelivered, s.botLang(ctx))
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		return result, nil
	}
	// A coded terminal refusal stays actionable. It does not auto-retry behind the owner's back: after the terminal is
	// free, repeating this same round resumes the already-recorded answer with the same client message id.
	if nodeRefusal(sendErr) && writeDelivered(sendErr) == "none" {
		receipt.Delivery = decisionAnswerBlocked
		receipt.LastError = decisionNotDeliveredReason(sendErr, s.botLang(ctx))
		if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
			return acceptResult{}, err
		}
		return acceptResult{taken: true, delivery: "blocked", undelivered: sendErr}, nil
	}
	receipt.LastError = clip(oneLine(i18n.Localize(sendErr, s.botLang(ctx))), 300)
	receipt.NeedsReconcile = writeDelivered(sendErr) != "none"
	if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	// The answer and supervision are already committed. Do not immediately replay an uncertain transport result: the
	// periodic recovery scan and an explicit repeat both reconcile the stable client message id before trying again.
	return decisionAnswerResult(&acceptAsk{Answer: &receipt}), nil
}

// decisionAnswerEcho checks the exact round/message id on the task's current Agent. Known unseen permits a retry;
// unknown keeps the receipt pending. A session/machine lookup failure is also unknown, never proof of non-delivery.
func (s *Service) decisionAnswerEcho(ctx context.Context, id string, a *acceptAsk) (seen, unknown bool, err error) {
	t, ok := s.todoNow(id)
	if !ok {
		return false, true, nil
	}
	// One list for the guard and the choice. The stored links keep Agents that were released, dismissed, or left on a
	// computer that cannot be asked, and taskAgents (which resolves them against the machines) leaves those out:
	// guarding on t.Agents while choosing from the resolved list asked pickTaskAgent for an agent that was not there
	// (#27079). No agent to ask is an unknown echo like any other: the receipt stays pending.
	agents := s.taskAgents(ctx, t)
	if len(agents) == 0 {
		return false, true, nil
	}
	lead := pickTaskAgent(agents)
	if lead.SessionID == "" {
		return false, true, nil
	}
	msgID := decisionSendClientMsgID(id, a.AskedAt, lead.SessionID, a.Answer.RelayText)
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var receipt proto.SessionEchoStatus
	callErr := s.call(probeCtx, lead.MachineID, proto.MethodSessionEchoStatus,
		proto.SessionEchoParams{SessionID: wireids.SessionID(lead.SessionID), ClientMsgID: wireids.ClientMsgID(msgID)}, &receipt)
	if callErr != nil || receipt.State == proto.EchoUnknown {
		return false, true, nil
	}
	return receipt.State == proto.EchoSeen, false, nil
}

type decisionAnswerSendBook struct{ running sync.Map }

func (s *Service) scheduleDecisionAnswer(id string, askedAt time.Time) {
	key := decisionAnswerSendKey(id, askedAt)
	if !s.beginDecisionAnswerSend(key) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		defer s.endDecisionAnswerSend(key)
		if err := s.deliverRecordedDecision(ctx, id, askedAt); err != nil {
			s.logf("task %s: recorded decision delivery: %v", id, err)
		}
	}()
}

func (s *Service) beginDecisionAnswerSend(key string) bool {
	_, busy := s.decisionSends.running.LoadOrStore(key, true)
	return !busy
}

func (s *Service) endDecisionAnswerSend(key string) {
	s.decisionSends.running.Delete(key)
}

func decisionAnswerSendKey(id string, askedAt time.Time) string {
	return id + "@" + askedAt.UTC().Format(time.RFC3339Nano)
}

// deliverRecordedDecision retries the exact committed answer through the same route as the first attempt. In
// particular, free-text answers use the direct owner route; they must not become hub-relayed capsules on retry.
func (s *Service) deliverRecordedDecision(ctx context.Context, id string, askedAt time.Time) error {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || a.Answer == nil || a.Answer.Delivery != decisionAnswerPending {
		return err
	}
	if a.Answer.NeedsReconcile {
		seen, unknown, echoErr := s.decisionAnswerEcho(ctx, id, a)
		if echoErr != nil || unknown {
			return echoErr
		}
		if seen {
			receipt := *a.Answer
			receipt.Delivery, receipt.NeedsReconcile, receipt.LastError = decisionAnswerSent, false, ""
			return s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt)
		}
	}
	_, err = s.deliverDecisionAnswerOnce(ctx, id, askedAt)
	return err
}

func (s *Service) updateDecisionAnswerDelivery(ctx context.Context, id string, askedAt time.Time, receipt decisionAnswerReceipt) error {
	receipt.UpdatedAt = time.Now().UTC()
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return errAcceptStore
	}
	cur := b.asks[id]
	if cur == nil || !cur.AskedAt.Equal(askedAt) || cur.Answer == nil {
		b.mu.Unlock()
		return nil
	}
	settled := cur.Answer.Delivery == decisionAnswerPending // a write may have been answered pending: tell the hub (#25289)
	cur.Answer = &receipt
	switch receipt.Delivery {
	case decisionAnswerSent:
		cur.TextDelivery = decisionTextAgent
	case decisionAnswerNone, decisionAnswerBlocked:
		cur.TextDelivery = decisionTextRecorded
	default:
		cur.TextDelivery = ""
	}
	if err := s.saveAcceptErrLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	cp := *cur
	b.mu.Unlock()
	s.askChanged(ctx)
	s.updateAskCards(ctx, id, cp)
	if settled {
		s.tellAnswerDelivery(id, askedAt, receipt.Delivery)
	}
	return nil
}

// tellAnswerDelivery tells a hub whose hello takes it how the way to its Agent ended for the answer to task id's round
// asked at askedAt (#25289), so it settles the receipts of the writes that were answered pending. Telling it again
// changes nothing there.
func (s *Service) tellAnswerDelivery(id string, askedAt time.Time, delivery string) {
	if d, handed, ok := agentdelivery.AnswerDelivered(delivery); ok && s.hello(context.Background()).TodoAnswerDelivery {
		_ = s.hub.Tell(assistantwire.EventTodoAnswerDelivery, assistantwire.TodoAnswerDelivery{Ref: decisionAnswerSendKey(id, askedAt), Delivered: d, Handed: handed})
	}
}

// replayPendingDecisionAnswers resumes durable outbox entries after a manager restart. Only answered rounds with an
// explicit receipt are eligible; historical asks and automatic defaults retain their old recovery paths. The receipts
// settled within retell are told to the hub again (#25289): one whose write it was still keeping as the delivery
// settled, or that it missed while away (a reconnect tells the last day's), settles now.
func (s *Service) replayPendingDecisionAnswers(ctx context.Context, retell time.Duration) {
	if s.hello(ctx).Assistant.DRQuarantine {
		return
	}
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return
	}
	var pending [][2]any
	var settled [][3]any
	for id, a := range b.asks {
		if a != nil && a.Answer != nil && a.Answer.Delivery == decisionAnswerPending {
			pending = append(pending, [2]any{id, a.AskedAt})
		} else if a != nil && a.Answer != nil && time.Since(a.Answer.UpdatedAt) < retell {
			settled = append(settled, [3]any{id, a.AskedAt, a.Answer.Delivery})
		}
	}
	b.mu.Unlock()
	for _, item := range pending {
		s.scheduleDecisionAnswer(item[0].(string), item[1].(time.Time))
	}
	for _, item := range settled {
		s.tellAnswerDelivery(item[0].(string), item[1].(time.Time), item[2].(string))
	}
}
