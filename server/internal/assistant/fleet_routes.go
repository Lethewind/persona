package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/actionbatchhost"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The apps' routes on the interactions and the sessions' states that are the manager's, relayed by the hub (as
// http.request) with the same shapes as when the hub answered them; while the manager is away the hub answers 503
// assistant_offline. The hub keeps checking what a device may do (an answer-only device's answers) before it relays,
// and answers the lists itself from what the manager told it (GET /api/v1/interactions, GET /api/v1/sessions).

// FleetRoutes are those routes.
var FleetRoutes = []string{
	"POST /api/v1/interactions/{id}/resolve",
	"POST /api/v1/interactions/{id}/clarify",
	"POST /api/v1/interactions/{id}/reanswer",
	"POST /api/v1/interactions/{id}/seen",
	"GET /api/v1/interactions/history",
	"POST /api/v1/sessions/{mid}/{sid}/seen",
}

// fleetHandler serves FleetRoutes, the rest going to next.
func (s *Service) fleetHandler(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/interactions/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		var res proto.Resolution
		if err := decodeBody(w, r, &res, 1<<18); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		res.AnsweredBy, res.Reason = "", ""                         // only the assistant's interaction_answer says it answered
		res.Remembered = false                                      // only the manager's own "Always allow" answers say so
		res.Late = false                                            // only the history's record of an answer after expiry says so
		res.Pending, res.ApprovalID, res.EditedFrom = false, "", "" // only internal detachable-hook release/grant sets pending/approval_id/edited_from
		id := r.PathValue("id")
		expected, err := cardanswer.Occurrence(r.Header)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var approver *assistantwire.HandoffApprover // the device the hub vouched may approve a hand-off card
		if a, ok := assistantwire.HandoffApproverOf(r.Context()); ok {
			approver = &a
		}
		// An answer through this route is a device's, the user's own on one of theirs (an extension's when the hub says
		// so): the history keeps it as such (interactions.ended_by), so it is told from a card that expired or was
		// withdrawn, or that someone answered for the user. The exact occurrence header still fences which card it answers.
		by := db.EndedByDevice
		if r.Header.Get(RoleHeader) == roleExtension {
			by = db.EndedByExtension
		}
		answerer, occurrence := cardanswer.Of(r.Header), expected // kept once taken, on the occurrence answered (#22663)
		if ix, open := s.openForAnswer(id); open && occurrence == nil {
			occurrence = &ix.CreatedAt
		}
		if cardanswer.NotOwner(r.Header) {
			// An extension's token or a scoped credential makes no standing grant: its "Always" allows this card once
			// (a kept grant would allow later owner-only cards unseen). It may only decline or dismiss a card the owner
			// alone decides (owner_only_cards.go); /choose comes here as a resolve too. Refused before anything is
			// claimed: the card stays pending for the owner.
			res.Always, res.AlwaysAllow = false, nil
			if ix, open := s.openForAnswer(id); open {
				if card := extensionAnswerRefused(ix, res); card.ownerOnly() {
					s.refuseOwnerOnly(w, r, ix, card, "resolve")
					return
				}
			}
		}
		ctx := r.Context()
		if !cardanswer.NotOwner(r.Header) {
			ctx = actionbatchhost.FromApp(ctx)
		}
		if err := s.resolveApprovedAt(db.WithEndedBy(ctx, by), id, res, approver, expected); err != nil {
			switch {
			case errors.Is(err, errCodexAnswerQueued):
				cardanswer.Record(s.store(), id, occurrence, answerer, s.logf) // taken: its delivery to Codex is on its way
				if r.Header.Get("Prefer") == "respond-async" {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(http.StatusAccepted)
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": proto.AnswerQueued})
				} else {
					// A client without the queued receipt would close the card on any 2xx.
					apierr.WriteCode(w, http.StatusConflict, "answer_queued", i18n.Err("assistant-codex_delivery.queued"))
				}
			case errors.Is(err, errCodexTerminalReview), errors.Is(err, errCodexTerminalOnly):
				apierr.WriteCode(w, http.StatusConflict, "terminal_only", err)
			case errors.Is(err, errNativeQuestionUnavailable):
				apierr.WriteCode(w, http.StatusConflict, "question_source_unavailable", i18n.Err("assistant-codex_delivery.unavailable_source"))
			case errors.Is(err, errCodexAnswerUnconfirmed):
				apierr.WriteCode(w, http.StatusConflict, proto.AnswerUnconfirmed, err)
			case errors.Is(err, errInvalidCodexQuestionAnswer):
				apierr.Write(w, http.StatusBadRequest, err)
			case errors.Is(err, errOutboundSettingsChanged):
				apierr.WriteCode(w, http.StatusConflict, "outbound_settings_changed", err)
			case errors.Is(err, outboundvoice.ErrApprovedTextMismatch):
				apierr.WriteCode(w, http.StatusConflict, "approved_text_mismatch", err)
			case errors.Is(err, outboundvoice.ErrAckRequired):
				apierr.WriteCode(w, http.StatusBadRequest, "voice_lint_ack_required", err)
			case errors.Is(err, outboundvoice.ErrInvalidEditReason):
				apierr.WriteCode(w, http.StatusBadRequest, "invalid_edit_reason", err)
			case errors.Is(err, errOutboundOwnerAnswer):
				apierr.Write(w, http.StatusForbidden, err)
			case errors.Is(err, errHandoffElsewhere):
				apierr.WriteCode(w, http.StatusForbidden, proto.CodeSecretHandoffElsewhere, err)
			case errors.Is(err, errSecretRunEnv):
				apierr.WriteCode(w, http.StatusForbidden, proto.CodeSecretRunEnvElsewhere, err)
			case errors.Is(err, errNotPending):
				s.writeEnded(r.Context(), w, id, res, err, r.Header.Get(RoleHeader) == roleExtension)
			case errors.Is(err, errInvalidElicitation), errors.Is(err, errInvalidQuestionCancel), errors.Is(err, errInvalidEditedAnswer),
				errors.Is(err, errInvalidSenderSelection), errors.Is(err, cardanswer.ErrMissingAllow), errors.Is(err, cardanswer.ErrMissingApprove), errors.Is(err, errMissingInteractionField):
				apierr.Write(w, http.StatusBadRequest, err)
			default:
				var refusal *commandInputRefusal
				if errors.As(err, &refusal) {
					// A refused line typed nothing: 409, the card stays answerable. An unconfirmed one may be in: 502,
					// as an answer whose outcome is unknown, so an app that does not know the code looks before retrying.
					status := http.StatusConflict
					if refusal.code == "command_input_unconfirmed" {
						status = http.StatusBadGateway
					}
					apierr.WriteCode(w, status, refusal.code, refusal)
					return
				}
				apierr.Call(w, err) // prompt_changed: 409, nothing pressed
			}
			return
		}
		cardanswer.Record(s.store(), id, occurrence, answerer, s.logf)
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/interactions/{id}/clarify", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text        string `json:"text"`
			ClientMsgID string `json:"client_msg_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		// This endpoint has no resolution or field-value envelope: clarification
		// cannot allow, deny, dismiss or attribute the card.
		expected, err := cardanswer.Occurrence(r.Header)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.clarifyAt(r.Context(), r.PathValue("id"), in.Text, strings.TrimSpace(in.ClientMsgID), nil, expected); err != nil {
			switch {
			case errors.Is(err, errClarifyUnavailable):
				apierr.Write(w, http.StatusGone, err)
			case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
				apierr.Call(w, err)
			default:
				apierr.Write(w, http.StatusBadRequest, err)
			}
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "pending": true})
	})
	mux.HandleFunc("POST /api/v1/interactions/{id}/reanswer", s.serveReanswer) // "Change answer" (fleet_delegate.go)
	mux.HandleFunc("POST /api/v1/interactions/{id}/seen", func(w http.ResponseWriter, r *http.Request) {
		s.markInteractionSeen(r.Context(), r.PathValue("id"))
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/v1/interactions/history", s.serveInteractionHistory) // interaction_history.go
	mux.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/seen", func(w http.ResponseWriter, r *http.Request) {
		m, ok := s.fleetMachine(r.PathValue("mid"))
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("unknown machine"))
			return
		}
		recorded := s.markSeen(r.Context(), m.ID, r.PathValue("sid"), s.agentPrefs().ParseSeenObservedAt(r.Body))
		apierr.WriteJSON(w, map[string]any{"ok": true, "recorded": recorded})
	})
	mux.Handle("/", next)
	return mux
}

// writeEnded answers a resolve of an ended interaction: 200 with already when already resolved (or same dismiss/cancel),
// else 410 with status/code/reason. Extensions (ext) never receive resolution fields (docs/extensions/extensions.md).
func (s *Service) writeEnded(ctx context.Context, w http.ResponseWriter, id string, r proto.Resolution, err error, ext bool) {
	var status, code, reason string
	var kept *proto.Resolution
	if just := (*answeredJustNow)(nil); errors.As(err, &just) {
		status, code, reason, kept = just.status, just.code, just.reason, &just.kept // just settled (#1230)
	} else if st := s.fleetStore(); st != nil {
		ctx, cancel := context.WithTimeout(ctx, historyTimeout)
		status, kept, _ = st.InteractionOutcome(ctx, id)
		cancel()
	}
	if status == "resolved" || (status == "dismissed" && r.Dismiss) ||
		(status == "cancelled" && r.IsQuestionCancel() && kept != nil && kept.Cancel) {
		out := map[string]any{"ok": true, "already": true, "status": status}
		if kept != nil && !ext {
			out["resolution"] = kept
		}
		apierr.WriteJSON(w, out)
		return
	}
	if status == "failed" && strings.HasPrefix(id, "cxq_") {
		apierr.WriteCode(w, http.StatusGone, proto.CodexAnswerGone, i18n.Err("assistant-codex_delivery.gone"))
		return
	}
	if code == "" {
		if c, rr, key := fleetview.EndedReasonMeta(status, kept); c != "" {
			code, reason, err = c, rr, i18n.Err(key)
		}
	}
	body := apierr.CodeBody(w, http.StatusGone, code, err)
	if status != "" && status != "pending" {
		body["status"] = status
	}
	if reason != "" {
		body["reason"] = reason
	}
	apierr.WriteBody(w, http.StatusGone, body)
}

// ---- the queue as the assistant's own code asks for it (it was the hub's: device.call, app.call) ----

// localSessions is sessions.list as localFleetDeviceCall answers it, for this manager's own readers: the decorated rows
// and the muted ones themselves, not encoded to JSON and decoded again, which was most of what a read cost (#3197).
// The rows share their slices and pointers with the devices' list, as every decorated row does: read, never written
// in place (proto.Session). false when the fleet is not this process's (the hub answers then).
func (s *Service) localSessions(machine string) (list []proto.Session, muted map[string]bool, ok bool, err error) {
	list, muted, _, ok, err = s.localSessionsComplete(machine)
	return list, muted, ok, err
}

func (s *Service) localSessionsComplete(machine string) (list []proto.Session, muted map[string]bool, complete, ok bool, err error) {
	if !s.fleetOn() || machine == DeviceAll {
		return nil, nil, false, false, nil
	}
	m, found := s.fleetMachine(machine)
	if !found {
		return nil, map[string]bool{}, false, true, ErrNoDevice
	}
	mark := s.archiveMark()
	raw, known, complete := s.decoratedUnarchivedSnapshot(m.ID, false)
	if known {
		var aerr error
		if list, _, aerr = s.archiveInventory(context.Background(), m.ID, raw, mark); aerr != nil {
			s.logf("load agent archives: %v", aerr)
		}
		list = s.withoutHubDeleted(m.ID, list)
	}
	muted = map[string]bool{}
	for i := range list {
		if s.mutedAs(m.ID, list[i].SessionID, list[i].SpaceName) { // mutedSessions, as a set
			muted[list[i].SessionID] = true
		}
	}
	return list, muted, complete, true, nil
}

// localFleetDeviceCall answers the device methods the hub answered from what was its (the pending interactions, the
// session lists as the apps get them, one session); false for the others.
func (s *Service) localFleetDeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, bool, error) {
	if !s.fleetOn() {
		return nil, false, nil
	}
	switch {
	case p.Method == DeviceInteractionsList:
		if p.Device == DeviceAll {
			out, err := json.Marshal(map[string]any{"interactions": s.visiblePendingInteractions()})
			return out, true, err
		}
		m, ok := s.fleetMachine(p.Device)
		if !ok {
			return nil, true, ErrNoDevice
		}
		list := slices.DeleteFunc(s.visiblePendingInteractions(), func(ix proto.Interaction) bool {
			return ix.MachineID != "" && ix.MachineID != m.ID
		})
		out, err := json.Marshal(map[string]any{"interactions": list})
		return out, true, err
	case p.Device == DeviceAll:
		return nil, false, nil
	case p.Method == DeviceSessionFollow || p.Method == DeviceSessionUnfollow:
		m, ok := s.fleetMachine(p.Device)
		if !ok {
			return nil, true, ErrNoDevice
		}
		var a struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(p.Params, &a); err != nil || a.SessionID == "" {
			return nil, true, fmt.Errorf("%s needs session_id", p.Method)
		}
		err := s.follow(ctx, m.ID, a.SessionID, p.Method == DeviceSessionFollow)
		return json.RawMessage(`{}`), true, err
	case p.Method == DeviceSessionsList:
		m, ok := s.fleetMachine(p.Device)
		if !ok {
			return nil, true, ErrNoDevice
		}
		list := s.decorated(m.ID)
		out, err := json.Marshal(map[string]any{"sessions": list, "muted": s.mutedSessions(m.ID, list)})
		return out, true, err
	case p.Method == DeviceSessionGet:
		m, ok := s.fleetMachine(p.Device)
		if !ok {
			return nil, true, ErrNoDevice
		}
		var a struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(p.Params, &a); err != nil {
			return nil, true, err
		}
		sess, ok, err := s.fleetSessionRow(ctx, m, a.SessionID)
		if err != nil {
			return nil, true, err
		}
		if ok {
			s.nameAgentRow(m.ID, &sess)
			// The node fills in no unified state: the callers that ask whether it works or waits for the user
			// (sessionBusy, waitTurnEnd, a repair's end) read the manager's, as the lists have it.
			if d, found := s.decoratedSession(m.ID, a.SessionID); found {
				sess.State, sess.PendingInteractions, sess.StateSince = d.State, d.PendingInteractions, d.StateSince
			} else if s.sessionHiddenByHubDeletion(m.ID, sess) {
				sess, ok = proto.Session{}, false
			}
			if ok {
				clearStoppedAgentFromAssistant(&sess)
				s.logicalHistory().ApplyRewindSwitch(ctx, &sess)
			}
		}
		out, err := json.Marshal(map[string]any{"session": sess, "ok": ok})
		return out, true, err
	}
	return nil, false, nil
}

// fleetSessionRow is session id on followed machine m as session.get starts it: the row its node listed, with the
// assistant flag and the space this manager gives it, read from memory. It carries none of the unified state
// session.get adds after (decoratedSession reads the deletion and archive ledgers and the snapshot's quiet marks), so a
// caller that needs only where the session runs (its directory, space and hidden flag) reads this instead and waits on
// neither the database nor a publishing snapshot.
func (s *Service) fleetSessionRow(ctx context.Context, m fleetMachine, id string) (proto.Session, bool, error) {
	sess, ok, err := s.readNodeSession(m.ID, id)
	if err != nil || !ok {
		return proto.Session{}, false, err
	}
	if !sess.LogicalPlaceholder {
		sess.Assistant = m.isAssistant(sess) || s.isStartedAssistant(ctx, m.ID, m, &sess)
	}
	if sess.Assistant && sess.Space == "" {
		if sess.LogicalPlaceholder {
			if sp, known := s.logicalHistory().LogicalRowSpace(ctx, sess); known {
				sess.Space = sp
			}
		} else {
			sess.Space = identity.SpaceOf(sess.Cwd)
		}
	}
	return sess, true, nil
}

// localFleetAppCall answers the interaction queue's app methods (interactions.get, interactions.answer,
// interactions.resolve); false for the others.
func (s *Service) localFleetAppCall(ctx context.Context, p AppCall) (json.RawMessage, bool, error) {
	if !s.fleetOn() || p.AppID != AppInteractions || p.Method == assistantwire.InteractionsOwnerAction {
		return nil, false, nil
	}
	var a struct {
		MachineID     string            `json:"machine_id"`
		SessionID     string            `json:"session_id"`
		InteractionID string            `json:"interaction_id"`
		Answers       map[string]string `json:"answers"`
		Reason        string            `json:"reason"`         // interactions.answer: why the assistant answered so (interaction_answer)
		SourceSession string            `json:"source_session"` // manager-only: the trusted assistant conversation that answered
		Resolution    proto.Resolution  `json:"resolution"`
		Text          string            `json:"text"`
		ClientMsgID   string            `json:"client_msg_id"`
		ChatID        string            `json:"chat_id"`
		MessageID     string            `json:"message_id"`
		Action        string            `json:"action"`
		Channel       string            `json:"channel"`
		CreatedAt     *time.Time        `json:"created_at"`
	}
	if err := json.Unmarshal(p.Params, &a); err != nil {
		return nil, true, err
	}
	var out any
	switch p.Method {
	case InteractionsGet:
		if ix, ok := s.pendingIx(a.InteractionID); ok {
			out = map[string]any{"interaction": ix, "ok": true}
		} else {
			out = interactionEndedReceipt(s, ctx, a.InteractionID)
		}
	case assistantwire.InteractionsAnswer:
		ok, attributionSent, err := s.answerQuestion(ctx, a.MachineID, a.SessionID, a.InteractionID, a.Answers, a.Reason, a.SourceSession)
		if errors.Is(err, errCodexAnswerQueued) {
			out = map[string]any{"ok": true, "status": proto.AnswerQueued}
			break
		}
		if err != nil {
			return nil, true, err
		}
		if ok {
			out = map[string]any{"ok": true, "attribution_sent": attributionSent}
		} else {
			out = map[string]any{"ok": false, "status": s.interactionOutcome(ctx, a.InteractionID)}
		}
	case InteractionsResolve:
		r, err := s.channelResolveAt(ctx, a.Channel, a.InteractionID, a.Resolution, a.Action, a.CreatedAt)
		if err != nil {
			return nil, true, err
		}
		out = r
	case assistantwire.InteractionsClarify:
		r, err := s.channelClarifyAt(ctx, a.Channel, a.InteractionID, a.Text, a.ClientMsgID, a.Action,
			&approvaldurable.ClarificationOrigin{Channel: a.Channel, ChatID: a.ChatID, MessageID: a.MessageID}, a.CreatedAt)
		if err != nil {
			return nil, true, err
		}
		out = r
	default:
		return nil, false, nil
	}
	b, err := json.Marshal(out)
	return b, true, err
}

// channelResolve answers a card as the user answered it in channel ch (interactions.resolve): only with the owner
// action the hub handed over with that press or message in ch (a card's for that card, a message's for a kind of
// card the channel takes typed), once — the hub takes it (interactions.owner_action, with the card's kind from the
// queue) before the card is answered. It is the user's own answer (no AnsweredBy).
func (s *Service) channelResolve(ctx context.Context, ch, id string, r proto.Resolution, action string) (any, error) {
	return s.channelResolveAt(ctx, ch, id, r, action, nil)
}

func (s *Service) channelResolveAt(ctx context.Context, ch, id string, r proto.Resolution, action string, expected *time.Time) (any, error) {
	id = strings.TrimSpace(id)
	ix, ok := s.pendingIx(id)
	if !ok {
		return interactionEndedReceipt(s, ctx, id), nil
	}
	if expected != nil && !ix.CreatedAt.Equal(*expected) {
		return map[string]any{"ok": false, "status": "stale"}, nil
	}
	if len(ix.Fields) > 0 {
		if r.Allow != nil && !*r.Allow {
			r.Values = nil
		} else if r.Allow == nil || r.Always || !channel.CanSubmitPermissionFields(ch, ix) {
			return nil, i18n.Err("assistant-channels_plugin.fill_in_app")
		}
	}
	if !editedAnswerAllowed(ix, r) {
		return nil, errInvalidEditedAnswer
	}
	if err := validateSenderSelection(ix, r); err != nil {
		return nil, err
	}
	var sourceFacts string
	s.questions.mu.Lock()
	if q := s.questions.m[id]; q != nil {
		sourceFacts = q.sourceFacts
	}
	s.questions.mu.Unlock()
	s.fleet.mu.Lock()
	if sf := preparedSourceFacts(s.fleet.interactions[id]); sf != "" {
		sourceFacts = sf
	}
	s.fleet.mu.Unlock()
	if err := outboundvoice.ValidateVoiceGateResolution(ix, r, sourceFacts); err != nil {
		return nil, err
	}
	params := map[string]any{"interaction_id": id, "action": action, "channel": ch, "kind": ix.Kind}
	if expected != nil {
		params["created_at"] = expected.Format(time.RFC3339Nano)
	}
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsOwnerAction, params, nil); err != nil {
		return nil, err
	}
	r.AnsweredBy, r.Remembered, r.Pending, r.ApprovalID, r.EditedFrom = "", false, false, "", ""
	if ownerActionProposal(ix) {
		expectation := &interactionExpectation{occurrence: &ix}
		if err := s.resolveOwnerProposalAt(ctx, ix, r, ownerActionCardProof(ix, ch), expectation); err != nil {
			if errors.Is(err, errNotPending) {
				return endedReceipt(s, ctx, id, err), nil
			}
			return nil, err
		}
		cardanswer.Record(s.store(), id, &ix.CreatedAt, cardanswer.InChannel(ch), s.logf)
		return map[string]any{"ok": true}, nil
	}
	var err error
	if expected == nil {
		err = s.resolve(id, r)
	} else {
		err = s.resolveAnswerAt(ctx, id, r, true, nil, nil, &interactionExpectation{occurrence: &ix})
	}
	if errors.Is(err, errCodexAnswerQueued) {
		cardanswer.Record(s.store(), id, &ix.CreatedAt, cardanswer.InChannel(ch), s.logf)
		return map[string]any{"ok": true, "status": proto.AnswerQueued}, nil
	}
	if err != nil {
		if errors.Is(err, errNotPending) {
			return endedReceipt(s, ctx, id, err), nil
		}
		return nil, err
	}
	cardanswer.Record(s.store(), id, &ix.CreatedAt, cardanswer.InChannel(ch), s.logf)
	return map[string]any{"ok": true}, nil
}

// channelClarify verifies the same fresh owner action as channelResolve, then
// takes the separate non-final path. Blank and over-limit input is rejected
// before that action is consumed. Field values never enter this envelope.
func (s *Service) channelClarify(ctx context.Context, ch, id, text, clientMsgID, action string, origin *approvaldurable.ClarificationOrigin) (any, error) {
	return s.channelClarifyAt(ctx, ch, id, text, clientMsgID, action, origin, nil)
}

func (s *Service) channelClarifyAt(ctx context.Context, ch, id, text, clientMsgID, action string, origin *approvaldurable.ClarificationOrigin, expected *time.Time) (any, error) {
	if err := validateClarifyQuestion(text); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if clientMsgID == "" {
		clientMsgID = "approval-question-" + id + "-" + randomHex(6)
	}
	ix, ok := s.pendingIx(id)
	if !ok {
		return interactionEndedReceipt(s, ctx, id), nil
	}
	if expected != nil && !ix.CreatedAt.Equal(*expected) {
		return map[string]any{"ok": false, "status": "stale"}, nil
	}
	if ch != channel.Feishu || !ix.CanClarify || ix.Private {
		return nil, errClarifyUnavailable
	}
	var proof struct {
		Token string `json:"clarification_proof"`
	}
	params := map[string]any{"interaction_id": id, "action": action, "channel": ch, "kind": ix.Kind,
		"clarify": true, "text": text, "client_msg_id": clientMsgID, "machine_id": ix.MachineID, "session_id": ix.SessionID}
	if expected != nil {
		params["created_at"] = expected.Format(time.RFC3339Nano)
	}
	if err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsOwnerAction, params, &proof); err != nil {
		return nil, err
	}
	if proof.Token != "" {
		ctx = assistantwire.WithClarificationProof(ctx, proof.Token)
	}
	var err error
	if expected == nil {
		err = s.clarify(ctx, id, text, clientMsgID, origin)
	} else {
		err = s.clarifyAt(ctx, id, text, clientMsgID, origin, expected)
	}
	if err != nil {
		if errors.Is(err, errClarifyUnavailable) {
			return map[string]any{"ok": false, "status": s.interactionOutcome(ctx, id)}, nil
		}
		return nil, err
	}
	return map[string]any{"ok": true, "pending": true}, nil
}
