package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) todoAcceptRoute() {
	// POST /api/v1/todos/{id}/accept {"asked_at"}: the Accept button of a `brief` item. It verifies the task when asked_at is
	// the round that waits now; a button of an earlier round, or a task already verified, is 409. A decision whose Agent
	// cannot take it now (offline, no live Agent, an authentication or transient failure before anything was typed:
	// decisionWaitsForSupervisor) is recorded and handed to the task's supervisor: {"ok":true,"delivered":"none","reason"}
	// (#17431). Any other failed send is 502 accept_not_taken (423 with the node's code when the node refused it, such as
	// dialog_open, #7343), and asks that cannot be read or an acceptance that
	// cannot be saved is 503. Delivery and verification-round conflicts are retryable 422 responses; no approval
	// is consumed in either case (conclusion.go, errAcceptStore). A send whose answer may have
	// reached the agent, or did before what followed failed, is 502 send_in_doubt (todo_write_outcome.go). A decision also takes
	// {"option"}: the label of the option chosen (the recommended one is what the plain press takes; no such option is
	// 400), or {"response"}: decide_yourself, not_what_i_asked or explain_first, which takes nothing and goes to the
	// task's supervisor (decision.go; any other value is 400).
	s.handleTodoAndTask("POST /api/v1/todos/{id}/accept", assistantwire.RouteTaskAccept, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change todos"))
			return
		}
		ctx := withOwnerDecisionAnswer(r.Context())
		if ownerFindingDropRequest(r) {
			ctx = context.WithValue(withOwnerFindingDrop(ctx), ownerDecisionCardKey{}, true)
		}
		if strings.TrimSpace(r.Header.Get(ExtensionHeader)) != "" {
			ctx = withoutCompositeOneShot(ctx)
		}
		var in struct {
			AskedAt           string            `json:"asked_at"`
			Option            string            `json:"option"`
			ExecutionMode     string            `json:"execution_mode"`
			ExecutionRevision string            `json:"execution_revision"`
			Response          string            `json:"response"`
			Answers           map[string]string `json:"answers"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.AskedAt == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("asked_at is required"))
			return
		}
		var ok bool
		if ctx, ok = permconfirm.ParseRouteExecution(ctx, in.ExecutionMode, in.ExecutionRevision,
			in.Option == "" || in.Response != "" || in.Answers != nil || isAskTodo(r.PathValue("id")) || !ownerFindingDropRequest(r),
			func() { writeTypedNothing(w, http.StatusBadRequest, "", errDecisionOption) }); !ok {
			return
		}
		preHash, preRec := s.secondOpinionDecisionSnapshot(ctx, r.PathValue("id"))
		var result acceptResult
		var err error
		if replay, found, replayErr := func() (acceptResult, bool, error) {
			if in.Response != "" || in.Answers != nil || isAskTodo(r.PathValue("id")) {
				return acceptResult{}, false, nil
			}
			result, found, err := s.replayDecisionAnswer(ctx, r.PathValue("id"), in.AskedAt, in.Option)
			if found && errors.Is(err, errDecisionOption) {
				// The round is already settled: a different option is stale, not a validation error against options that
				// no longer need to be actionable.
				return acceptResult{}, true, errAskStale
			}
			return result, found, err
		}(); found {
			result, err = replay, replayErr
		} else {
			switch {
			case isAskTodo(r.PathValue("id")):
				if in.Response != "" {
					apierr.Write(w, http.StatusBadRequest, errDecisionOption)
					return
				}
				result, err = s.chooseExpiredQuestion(ctx, r.PathValue("id"), in.AskedAt, in.Option, in.Answers)
			case in.Answers != nil:
				apierr.Write(w, http.StatusBadRequest, errDecisionOption)
				return
			case in.Response != "" && in.Option != "":
				apierr.Write(w, http.StatusBadRequest, errors.New("give option or response, not both"))
				return
			case in.Response != "":
				if !slices.Contains(ownerResponses, in.Response) {
					apierr.Write(w, http.StatusBadRequest, errors.New("response must be decide_yourself, not_what_i_asked or explain_first"))
					return
				}
				result.taken, err = s.ownerCannotAnswer(ctx, r.PathValue("id"), in.AskedAt, in.Response)
			case in.Option != "":
				result, err = s.chooseOption(ctx, r.PathValue("id"), in.AskedAt, in.Option)
			default:
				// Brief / 1-click accept omits an explicit option and does not display the
				// follow_up_message preview; fail closed on composite one-shot grants.
				result, err = s.acceptTryFromApp(withoutCompositeOneShot(ctx), r.PathValue("id"), in.AskedAt)
			}
		}
		if errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			writeTypedNothing(w, http.StatusConflict, "execution_permission_changed", err)
			return
		}
		if errors.Is(err, errFindingDropOwnerRequired) {
			writeTypedNothing(w, http.StatusBadGateway, "accept_not_taken", err)
			return
		}
		if errors.Is(err, errCloseNotConfirmed) {
			writeTypedNothing(w, http.StatusUnprocessableEntity, "todo_close_not_confirmed", err)
			return
		}
		if errors.Is(err, errDecisionOption) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		} else if errors.As(err, new(answerRecorded)) { // a blocked round takes only its recorded answer (#25534)
			writeTypedNothing(w, http.StatusConflict, "answer_recorded", err)
			return
		}
		if errors.Is(err, db.ErrTodoDeliveryChanged) || errors.Is(err, db.ErrTodoRepositoryRevision) {
			s.logf("task %s: acceptance delivery guard: %v", r.PathValue("id"), err)
			writeTypedNothing(w, http.StatusUnprocessableEntity, "todo_accept_delivery_changed", i18n.Err("assistant-reports.accept_delivery_changed"))
			return
		}
		if errors.Is(err, errAskStale) {
			// The round the card names is over or no longer the current one. Answer like the asks route: 409
			// ask_stale with the row as it is now, so the client reconciles the card instead of offering a retry
			// that can never succeed.
			s.writeAskStale(w, r, r.PathValue("id"), err)
			return
		}
		if errors.Is(err, db.ErrTodoStateConflict) {
			s.logf("task %s: acceptance round guard: %v", r.PathValue("id"), err)
			writeTypedNothing(w, http.StatusUnprocessableEntity, "todo_accept_round_changed", i18n.Err("assistant-reports.accept_round_changed"))
			return
		}
		if errors.Is(err, errAcceptDeliveryHost) {
			writeTypedNothing(w, http.StatusUnprocessableEntity, "accept_not_taken", err)
			return
		}
		if errors.Is(err, errAcceptDeliveryQuery) {
			writeTypedNothing(w, http.StatusServiceUnavailable, "accept_not_taken", err)
			return
		}
		if errors.Is(err, errAcceptStore) { // nothing accepted: the button works again once the store answers
			s.logf("task %s: acceptance store failure: %v", r.PathValue("id"), err)
			writeTypedNothing(w, http.StatusServiceUnavailable, "todo_accept_store_unavailable", i18n.Err("assistant-reports.accept_store_unavailable"))
			return
		}
		if isInvestigationGuardError(err) {
			// Unconfirmed or open investigation findings block closing the task, not Agent delivery.
			// Use 422 so older apps keep the button retryable (unlike 409) and do not show a 502 delivery failure.
			writeTypedNothing(w, http.StatusUnprocessableEntity, "investigation_findings_pending", err)
			return
		}
		if delivered := writeDelivered(err); err != nil && delivered != "none" {
			// The words may be with the Agent already, or are (todo_write_outcome.go): a failure every app shows, never
			// "nothing was changed", so the owner looks before taking it again. The button works again (the round still
			// waits), as for any 502.
			writeInDoubt(w, http.StatusBadGateway, err, delivered, answerInDoubtKeys)
			return
		}
		if nodeRefusal(err) {
			// The node refused with a code it words itself (a dialog open in the terminal, a draft in its input box):
			// that code and the node's details, so the app can say what to do first instead of "try again later".
			// Nothing was taken; the button works again (#7343). Not the 409 every other node call answers
			// (apierr.Call): on this route the apps already installed (iOS, Android, older web pages) read any 409 as
			// "this round is over" and lock the button, though nothing reached the agent. 423 Locked (the terminal is
			// held by the dialog) is a failure to every one of them, which shows the hub's sentence and keeps the button.
			writeNodeRefusal(w, http.StatusLocked, err)
			return
		}
		if err != nil { // another delivery failure: nothing typed or taken, the button works again
			// In the request's language, the reason too when the hub words it (an offline computer, no agent).
			writeTypedNothing(w, http.StatusBadGateway, "accept_not_taken", i18n.Err("assistant-reports.accept_not_taken",
				i18n.Args{"error": clip(oneLine(i18n.Localize(err, s.models().RequestCtxLang(r.Context()))), 120)}))
			return
		}
		if !result.taken {
			if a, ok := s.askCopy(r.PathValue("id")); ok && decideAsk(&a) {
				// A decision ended between askRound and the claim (another device, a supervisor review, withdrawal).
				// Name the same stale conflict as the asks route and carry the current row.
				s.writeAskStale(w, r, r.PathValue("id"), errAskStale)
				return
			}
			apierr.Write(w, http.StatusConflict, i18n.Err("assistant-feishu_cards.already_handled"))
			return
		}
		s.recordSecondOpinionDecisionOutcome(ctx, r.PathValue("id"), secondopinionadapt.ClassifyDecisionAcceptAction(in.Option, in.Response, preRec, in.Answers != nil), preHash)
		reply := acceptRouteReply{OK: true, StillRunning: result.stillRunning.stillRunning()}
		if result.delivery == "blocked" && result.undelivered != nil {
			body := apierr.CallStatusBody(w, http.StatusLocked, result.undelivered)
			body["recorded"], body["delivered"] = true, "none" // nothing typed; the answer kept (#25289)
			apierr.WriteBody(w, http.StatusLocked, body)
			return
		}
		if result.delivery == "pending" {
			reply.Delivered = "pending"
			body := map[string]any{"ok": true, "delivered": "pending"}
			if reply.StillRunning != nil {
				body["still_running"] = reply.StillRunning
			}
			apierr.WriteBody(w, http.StatusAccepted, body)
			return
		}
		if result.undelivered != nil {
			reply.Delivered, reply.Reason = "none", decisionNotDeliveredReason(result.undelivered, s.models().RequestCtxLang(r.Context()))
		} else if result.supervisorHandled {
			reply.Delivered = "none"
			reply.Reason = i18n.T(s.models().RequestCtxLang(r.Context()), "assistant-reports.finding_drop_for_supervisor")
		}
		apierr.WriteJSON(w, reply)
	})
}

// nodeRefusal is err a node's coded refusal (*rpc.Error with a code other than a transport failure's): nothing was
// typed, and its code says why.
func nodeRefusal(err error) bool { return permconfirm.NodeRefusal(err) }

// decisionWaitsForSupervisor reports whether a decision whose send failed is recorded and handed to the task's
// supervisor instead of staying with the owner (#17431): nothing can receive it now (noAgentCanTake), its computer is
// away or its agents could not be listed, or the send failed before anything was typed (an authentication failure on
// the node, a transient RPC failure, a request that never went out). Never a coded node refusal the owner acts on (a
// dialog open in the terminal, a draft in its input box: 423), a send that may have reached the Agent (send_in_doubt),
// or the task's own state (completed, not found, the store).
func decisionWaitsForSupervisor(err error) bool {
	return permconfirm.DecisionWaitsForSupervisor(err, noAgentCanTake(err), writeDelivered(err), errAcceptStore)
}

// decisionNotDeliveredReason is why a recorded decision did not reach its Agent, as the owner and the supervisor read it: one
// line in l, clipped, with anything token-like blanked.
func decisionNotDeliveredReason(err error, l i18n.Lang) string {
	return clip(oneLine(githubwire.Scrub(i18n.Localize(err, l))), 120)
}

// acceptRouteReply is the accept route's answer to a decision taken. Delivered "none": it was recorded and handed to the
// task's supervisor because no Agent could take it now, Reason saying why.
type acceptRouteReply struct {
	OK           bool                            `json:"ok"`
	Delivered    string                          `json:"delivered,omitempty"` // pending: recorded, Agent delivery not confirmed
	Reason       string                          `json:"reason,omitempty"`
	StillRunning *assistantwire.TodoStillRunning `json:"still_running,omitempty"` // what its Agent still runs (#25811)
}

const timeKeyLayout = time.RFC3339Nano

// acceptReviewRound accepts task id when the round the button was made for
// (askedAt, as the card wrote it) is the round that waits now. The card is not one of the ask's own messages, so
// acceptTry cannot tell an old round's button from a current one by its message id. The errors are acceptTry's: a
// decision whose recommendation did not reach the agent, or errAcceptStore (the asks cannot be read or the acceptance
// saved), which is not "another round".
func (s *Service) acceptReviewRound(ctx context.Context, id, askedAt string) (acceptResult, error) {
	ctx = withoutCompositeOneShot(ctx)
	at, err := time.Parse(timeKeyLayout, askedAt)
	if err != nil {
		return acceptResult{}, nil
	}
	s.reviewDismissals.actions.acquire(id)
	defer s.reviewDismissals.actions.release(id)
	return s.acceptTryAsDismissalLocked(ctx, id, "", at, false)
}
