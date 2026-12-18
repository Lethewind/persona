package hub

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Sending a message from the phone (docs/protocol/protocol.md "Sending messages"). The app sends each message with its own
// client_msg_id and resends what got no answer with the same id; the node types it into the agent's terminal. A
// message must arrive once: the hub remembers every id — in memory while a send runs, in Postgres after — so a retry
// is answered from what happened instead of typed again, also after the node reconnected (a new node process knows
// nothing of earlier sends) or the hub restarted. A send whose connection broke while it was being typed is
// "unknown": the retry is not typed, and the app asks the user to look before sending again (with a new id).

const (
	sendDelivered = db.SendStateDelivered
	sendUnknown   = db.SendStateUnknown
	sendSending   = db.SendStateSending
	// sendLater: nothing was typed, and the conversation's manager keeps the message and sends it again by itself
	// (#10194, keepUndelivered): a retry of the id is answered as kept, never sent from here.
	sendLater = db.SendStateLater
)

type sendLog struct {
	mu      sync.Mutex
	flights map[string]*sendFlight
}

// sendFlight is one client_msg_id's send: retries arriving while it runs wait for it and get the same answer.
type sendFlight struct {
	done   chan struct{}
	status int
	body   []byte
	at     time.Time
}

// join returns the flight for id and whether this request is the one to send it.
func (l *sendLog) join(id string) (*sendFlight, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.flights == nil {
		l.flights = map[string]*sendFlight{}
	}
	for k, f := range l.flights {
		if time.Since(f.at) > 10*time.Minute {
			delete(l.flights, k)
		}
	}
	if f := l.flights[id]; f != nil {
		return f, false
	}
	f := &sendFlight{done: make(chan struct{}), at: time.Now()}
	l.flights[id] = f
	return f, true
}

// forget drops an id whose send typed nothing, so a retry sends it.
func (l *sendLog) forget(id string, f *sendFlight) {
	l.mu.Lock()
	if l.flights[id] == f {
		delete(l.flights, id)
	}
	l.mu.Unlock()
}

// withoutControls drops what acts on a terminal rather than being read: line breaks and tabs stay.
func withoutControls(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) && c != '\n' && c != '\t' {
			return -1
		}
		return c
	}, s)
}

type sendTimingKey struct{}

type sendTiming struct {
	hub   *Hub
	id    string
	start time.Time
}

func (s *sendTiming) mark(phase string, ok bool) {
	if s != nil && s.hub.logger != nil {
		s.hub.logf("send_timing trace=%s phase=%s elapsed_ms=%d ok=%t", s.id, phase, time.Since(s.start).Milliseconds(), ok)
	}
}

func sendTimingOf(ctx context.Context) *sendTiming {
	s, _ := ctx.Value(sendTimingKey{}).(*sendTiming)
	return s
}

func (h *Hub) sendMessage(w http.ResponseWriter, r *http.Request, m *Machine) {
	started := time.Now()
	p, ok := optionalObject(w, r, proto.MessageBodyLimit)
	if !ok {
		return
	}
	if raw, present := p["steer"]; present {
		if _, ok := raw.(bool); !ok {
			writeErrCode(w, http.StatusBadRequest, "invalid_steer", i18n.Err("hub-send.invalid_steer"))
			return
		}
	}
	if id, _ := p["client_msg_id"].(string); strings.HasPrefix(id, assistantwire.FirstMessageIDPrefix) || strings.HasPrefix(id, proto.A2ADeliveryPrefix) || strings.HasPrefix(id, proto.SegmentOnceIDPrefix) {
		// Reserve first-message and internal relay IDs for server delivery.
		writeErrCode(w, http.StatusBadRequest, "client_msg_id_reserved", i18n.Err("hub-send.reserved_id"))
		return
	}
	sid := r.PathValue("sid")
	strict := annotationSend(r)
	if strict {
		text, _ := p["text"].(string)
		if strings.TrimSpace(text) == "" {
			writeErr(w, http.StatusBadRequest, errors.New("text is required"))
			return
		}
		// This route takes content only, not client-directed send controls.
		for key := range p {
			if key != "text" && key != "images" && key != "client_msg_id" {
				writeErr(w, http.StatusBadRequest, errors.New("unsupported annotation message field"))
				return
			}
		}
	}
	// The pictures this message carries, never those before it in the conversation (#12973).
	if images, _ := p["images"].([]any); len(images) > 0 {
		if row, _ := m.session(sid); apierr.ImagesOverLimit(w, proto.HubImageLimits.For(row.Agent), len(images)) {
			return
		}
	}
	if terminalAgentSend(r.Context()) {
		if _, ok := h.terminalAgentTarget(m, sid); !ok {
			h.refuseTerminalAgent(w, r)
			return
		}
		hold, present := p["hold_when_away"].(bool)
		if !present || hold != requestDeclares(r, featureAgentMessageHold) {
			writeCode(w, http.StatusBadRequest, "invalid_hold",
				i18n.T(h.requestLang(r), "agent-send.invalid_hold"), map[string]any{"delivered": "none"})
			return
		}
		text, _ := p["text"].(string)
		if len(p) != 3 || strings.TrimSpace(text) == "" || len(text) > devicewire.MaxTerminalAgentMessageBytes {
			writeCode(w, http.StatusBadRequest, "invalid_terminal_message",
				i18n.T(h.requestLang(r), "agent-send.invalid_text"), map[string]any{"delivered": "none"})
			return
		}
		delete(p, "hold_when_away")
	}

	if caller := principalOf(r.Context()); caller.Role == roleScoped {
		row, exists := m.session(sid)
		if !exists || spaceSession(&row) {
			writeErr(w, http.StatusNotFound, errors.New("no such session"))
			return
		}
		if !slices.Contains(caller.Scopes, extwire.ScopeAgentsPermissionMode) && scopedSendNeedsPermissionMode(row, p) {
			scopedPermissionDenied(w, extwire.ScopeAgentsPermissionMode)
			return
		}
	} else if caller.Role == roleExtension {
		if rawMode, hasMode := p["permission_mode"]; hasMode {
			if rawMode == nil {
				delete(p, "permission_mode")
			} else if mode, ok := rawMode.(string); !ok || mode != "" {
				if why := h.extensionModeRefused(caller, m.cfg.ID, sid, map[string]any{"permission_mode": rawMode}); why != "" {
					h.refuseExtensionMode(w, r, caller, m.cfg.ID, sid, mode, why)
					return
				}
			} else {
				delete(p, "permission_mode")
			}
		}
	}
	if todoID, _ := p["todo_id"].(string); todoID != "" && principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return
	}
	if answerOnly(r) {
		// Validate this caller's target before joining another request's receipt.
		s, ok := m.session(sid)
		if !ok || len(h.shown(m.cfg.ID, []proto.Session{s})) == 0 {
			writeErr(w, http.StatusNotFound, errors.New("no such session"))
			return
		}
		text, _ := p["text"].(string)
		text = withoutControls(text)
		if strings.TrimSpace(text) == "" {
			writeErr(w, http.StatusBadRequest, errors.New("text is required"))
			return
		}
		said := map[string]any{"session_id": sid, "text": text}
		if id, ok := p["client_msg_id"]; ok {
			said["client_msg_id"] = id
		}
		p = said
	}
	id, _ := p["client_msg_id"].(string)
	timing := &sendTiming{hub: h, id: proto.SendTraceID(id), start: started}
	r = r.WithContext(context.WithValue(r.Context(), sendTimingKey{}, timing))
	timing.mark("hub_received", true)
	if id == "" {
		h.sendMessageOnce(w, r, m, p)
		return
	}
	// Join before manager preparation, not just terminal delivery. A duplicate must neither prepare another turn nor
	// reset an already executing turn's state. The annotation entry already single-flights through its target-bound
	// client operation. Never borrow a plain send's result as proof of annotation delivery.
	var f *sendFlight
	first := true
	if strict {
		f = &sendFlight{done: make(chan struct{})}
	} else {
		f, first = h.sends.join(id)
	}
	if !first {
		select {
		case <-f.done:
			// HTTP replays the receipt. Re-broadcasting this older terminal event
			// could clear a newer retry's Processing state for the same ID.
			writeRaw(w, f.status, f.body)
		case <-r.Context().Done():
		}
		return
	}
	h.toSubscribers(m.cfg.ID, sid, proto.MessageSendState{Type: proto.MessageSendStateEventType, MachineID: wireids.MachineID(m.cfg.ID),
		SessionID: wireids.SessionID(sid), ClientMsgID: wireids.ClientMsgID(id), State: proto.MessageSendProcessing, At: time.Now().UTC()})
	timing.mark("processing_sent", true) // the feedback latency ends here (telemetry's persona.message.feedback)
	// Receipt is not durable delivery. Keep the original flight alive even when
	// the HTTP caller disconnects during manager preparation.
	row, _ := m.session(sid)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clientop.SendWait(p, row))
	defer cancel()
	rec := &bufferedResponse{header: http.Header{}, lang: h.requestLang(r)}
	h.sendMessageOnce(rec, r.WithContext(ctx), m, p)
	f.status, f.body = rec.status, rec.body.Bytes()
	state := h.messageSendState(m.cfg.ID, sid, id, f.status, f.body)
	close(f.done)
	if !strict && state == proto.MessageSendFailed {
		h.sends.forget(id, f) // preparation or delivery typed nothing: retry remains safe
	}
	for key, values := range rec.header {
		w.Header()[key] = values
	}
	writeRaw(w, f.status, f.body)
}

// messageSendState only reports the transport outcome; session state belongs to
// the manager and node, and may already describe another running turn.
func (h *Hub) messageSendState(mid, sid, id string, status int, body []byte) proto.MessageSendStatus {
	state := proto.MessageSendFailed
	var out struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &out)
	if status == http.StatusOK {
		state = proto.MessageSendDelivered
	} else if status == http.StatusAccepted && out.Delivered == sendLater {
		state = proto.MessageSendKept
	} else if out.Delivered == sendUnknown {
		state = proto.MessageSendUnknown
	}
	h.toSubscribers(mid, sid, proto.MessageSendState{Type: proto.MessageSendStateEventType, MachineID: wireids.MachineID(mid),
		SessionID: wireids.SessionID(sid), ClientMsgID: wireids.ClientMsgID(id), State: state, At: time.Now().UTC()})
	return state
}

var reservedSendFields = []string{
	"creation_id",
	"incarnation",
	"caller",
	"submission",
	"share_authority",
	"skill_owner",
	"owner_subject",
	"owner_approval_handled",
	"launcher_note",
	"todo_creation_id",
	"share_mode",
	"share_delegation",
	"relay_from", // who wrote a relayed message, which only a manager names (node/claudepeer.go peerVoice, #25790)
	"relay_from_machine", "relay_from_runtime",
	"relay_from_session", // the conversation a held message's card tells when the owner declines it (#25941)
}

// stripReservedSendFields removes internal hub/manager/share metadata fields case-insensitively so
// neither HTTP callers nor direct internal callers can spoof them into downstream Go struct unmarshals.
func stripReservedSendFields(p map[string]any) {
	for k := range p {
		for _, reserved := range reservedSendFields {
			if strings.EqualFold(k, reserved) {
				delete(p, k)
				break
			}
		}
	}
}

func (h *Hub) sendMessageOnce(w http.ResponseWriter, r *http.Request, m *Machine, p map[string]any) {
	sid := r.PathValue("sid")
	terminal := terminalAgentSend(r.Context())
	strict := annotationSend(r)
	if strict && !h.annotationTarget(m, sid) {
		refuseAnnotationTarget(w)
		return
	}
	var s proto.Session
	var known bool
	if terminal {
		// The row used to route a terminal send must first pass the Agent
		// check. Do not reclassify it as a Persona chat after owner callbacks.
		s, known = h.terminalAgentTarget(m, sid)
		if !known {
			h.refuseTerminalAgent(w, r)
			return
		}
	}
	p["session_id"] = sid
	todoID, _ := p["todo_id"].(string)
	delete(p, "todo_id")
	if todoID != "" && principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return
	}
	text, isText := p["text"].(string)
	clientMsgID, _ := p["client_msg_id"].(string)
	if !terminal && !strict && channel.FromClientMsgID(clientMsgID, []string{"voice"}) == "voice" {
		r = h.withVerifiedVoiceOrigin(r)
	}
	if isText && strings.TrimSpace(text) != "" || p["images"] != nil {
		r = h.captureHumanSubmission(r, text)
	}
	indirect := viaMarked(p["via"]) // Siri or the share sheet: delivered, but not the owner's own input for project review
	stripReservedSendFields(p)
	var start freshStart
	fresh := false
	if isText && strings.TrimSpace(text) != "" && !answerOnly(r) {
		// The first message of an agent started for a todo with none: a new agent's first prompt, with its project's
		// background and the todo's decisions first (#2820; iOS and Android send it without todo_id).
		if f, ok := h.fresh.peek(m.cfg.ID, sid); ok && (todoID == "" || todoID == f.todoID) {
			start, fresh = f, true
		}
	}
	handoffAgent := ""
	if c, ok := m.session(sid); ok {
		handoffAgent = c.Agent
	}
	if todoID != "" {
		// The manager checks the todo (404, 409, 503 assistant_offline while it is away); handed to the agent for it,
		// the calls already made on it go first (#1618).
		hand := assistantwire.TodoHandoff{TodoID: todoID, Text: text, Agent: handoffAgent}
		if fresh {
			hand.New, hand.MachineID, hand.Cwd = true, m.cfg.ID, start.cwd
		}
		decided, images, ok := h.todoHandoff(r.Context(), w, hand)
		if !ok {
			return
		}
		if isText {
			p["text"] = decided
			if strings.TrimSpace(decided) != "" {
				mergeTodoImages(p, images)
			}
		}
	} else if fresh {
		decided, images := h.todoStartText(r.Context(), assistantwire.TodoHandoff{TodoID: start.todoID, Text: text, New: true,
			MachineID: m.cfg.ID, Cwd: start.cwd, Agent: handoffAgent})
		p["text"] = decided
		if strings.TrimSpace(decided) != "" {
			mergeTodoImages(p, images)
		}
	}
	spokeSession, spokeKnown := s, known
	if !terminal {
		spokeSession, spokeKnown = m.session(sid)
	}
	if spokeKnown && (!terminal && m.isAssistant(spokeSession) || isText && strings.TrimSpace(text) != "") {
		// The manager also observes owner messages to Agents before delivery, so a task's decision default can pause.
		person := personSent(r.Context())
		spoke := assistantwire.UserSpokeParams{
			SessionRef: assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: sid},
			At:         time.Now().UTC(),
			Sender:     assistantwire.UserSpokeSenderOther,
		}
		if person && !terminal {
			spoke.Sender = assistantwire.UserSpokeSenderPerson
		}
		// A person's own app supplies the text for every conversation, including a supervisor / direction
		// conversation: its needs_user decision cards are answered there too, and this event reaches the manager
		// before the message is persisted, so the text cannot be recovered from transcript history at this point.
		// The text carries the send's client_msg_id, the same id its session.assistant_sent names: a choice that
		// must not settle before delivery waits for it (#13041).
		if isText && person {
			spoke.Text = text
			spoke.ClientMsgID = wireids.ClientMsgID(clientMsgID)
			// Provenance (#15641) marks a send to an Agent only, never the assistant's own conversations, and says
			// which route it came through: any full device opens the Agent-message route, so a send through it is not
			// the owner's own input (#22055).
			if terminal {
				spoke.Source = assistantwire.InputAgentMessage
			} else if !m.isAssistant(spokeSession) {
				spoke.Source = assistantwire.OwnerInputApp
			}
		}
		h.asstOf(h.sessionOwner(m.cfg.ID, sid)).userSpoke(r.Context(), spoke)
	}
	if !terminal {
		s, known = m.session(sid)
	}
	picked := "" // a model picked in the chat's chip that the message runs on (#1644)
	assistantConv := false
	var asSent map[string]any // the app's message as it came, kept when it cannot go in (keepUndelivered)
	note := ""                // the main chat runs on another launcher than configured (#4659): told in a delivered send's answer
	shareTurnDelivered := false
	if !terminal && (h.isMainOn(m.cfg.ID, sid) || known && (s.Assistant || m.isAssistant(s))) {
		assistantConv = true
		// One of the assistant's conversations: it says what the message runs on (and, the first one to a new main
		// conversation started empty, what the old one left before it).
		asked, _ := p["model"].(string)
		// An explicit Queue choice overrides the saved preference for this
		// message. The manager still decides whether the owner preempts a background round.
		if p["steer"] == false {
			p["interject_background"] = false
		}
		asSent = keepableMessage(p)
		sendCtx := r.Context()
		if !h.isMember() && !strict && !answerOnly(r) && !indirect && personSent(sendCtx) && !legacyAppOwner(sendCtx) && clientMsgID != "" {
			if caller := devicewire.CallerOf(sendCtx); caller.Kind == devicewire.CallerKindDevice &&
				caller.OwnerSubject != "" && caller.CredentialID != "" && caller.BindingRevision >= 1 && caller.AdmissionID != "" {
				if delStore := h.shareDelegationStore(); delStore != nil {
					shareTurnTok := rand.Text() + rand.Text()
					if putErr := delStore.PutShareDelegationTurn(sendCtx, shareTurnTok, db.ShareDelegationTurn{
						ManagerID:           h.sessionOwner(m.cfg.ID, sid),
						ConversationMachine: m.cfg.ID,
						ConversationSession: sid,
						ClientMsgID:         clientMsgID,
						Issuer:              caller.Issuer,
						CredentialID:        string(caller.CredentialID),
						OwnerSubject:        caller.OwnerSubject,
						BindingRevision:     caller.BindingRevision,
						AdmissionID:         string(caller.AdmissionID),
						MaxClaims:           shareDelegationMaxClaims,
						ExpiresAt:           time.Now().UTC().Add(shareDelegationTurnTTL),
					}); putErr == nil {
						tokToRevoke := shareTurnTok
						defer func() {
							if !shareTurnDelivered {
								revCtx, revCancel := context.WithTimeout(context.Background(), 5*time.Second)
								defer revCancel()
								_ = delStore.RevokeShareDelegationTurn(revCtx, tokToRevoke)
							}
						}()
						sendCtx = withShareTurnToken(sendCtx, shareTurnTok)
					}
				}
			}
		}
		var err error
		if note, err = h.assistantSend(sendCtx, m, sid, p); err != nil {
			// Older owner messages to it are kept undelivered: this one is kept behind them, never sent first.
			if id, _ := asSent["client_msg_id"].(string); !strict && id != "" && rpcCodeOf(err) == assistantwire.CodeUndeliveredAhead {
				if status, body, ok := h.keepUndelivered(r.Context(), m, sid, asSent, assistantwire.CodeUndeliveredAhead, ""); ok {
					h.recordAcceptedProjectReviewInput(r.Context(), r, m.cfg.ID, sid, id, nil, indirect)
					writeRaw(w, status, body)
					return
				}
			}
			writeSendAssistantErr(w, r, err)
			return
		}
		if target, _ := p["owner_approval_handled"].(string); target != "" {
			// The manager verified and resolved this exact owner-action reply. It is
			// not a conversation turn, so no node send or model execution follows.
			delete(p, "owner_approval_handled")
			body, _ := json.Marshal(map[string]any{"ok": true, "approval_reply": true, "interaction_id": target})
			writeRaw(w, http.StatusOK, append(body, '\n'))
			return
		}
		if kept, _ := p["model"].(string); strings.TrimSpace(asked) != "" && kept == strings.TrimSpace(asked) {
			picked = kept
		}
	} else if l, _ := p["launcher"].(string); l == "" && known && resumesWithoutLauncher(s) {
		h.applyResumeLauncher(r.Context(), m, sid, p) // the manager's (agents_link.go)
	}
	if strict && (p["session_id"] != sid || p["client_msg_id"] != clientMsgID || !h.annotationTarget(m, sid)) {
		refuseAnnotationTarget(w)
		return
	}
	// The send carries on when the phone stops waiting (backgrounded, network gone): it may be typing already, and
	// its outcome is what the retry gets. Resuming an offline session can take a while (shell + claude startup).
	// One sent while the session still starts waits for claude to be ready (node/starting.go); one to a session that is
	// not running resumes it first. Either can wait minutes on a busy machine (node's claudeStartWait, #1396).
	row := s
	if !terminal {
		row, _ = m.session(sid)
	}
	// The manager may already show a card that has not reached the node.
	// Explicit Queue also overrides Codex Assistant's legacy mid-turn steer.
	if row.BlocksSteer() {
		p["steer"] = false
		delete(p, "interject_background")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clientop.SendWait(p, row))
	defer cancel()
	id, _ := p["client_msg_id"].(string)
	if ch := channel.FromClientMsgID(id, []string{"voice"}); ch != "" {
		h.channelNoted(ch, m.cfg.ID, sid) // a voice conversation's errand (docs/extensions/channels.md "Source markers")
	}
	l := h.requestLang(r)
	external := s.SourceKind != ""
	if !terminal {
		row, found := m.session(sid)
		external = found && row.SourceKind != ""
	}
	if external && id == "" {
		callErr(w, r, &rpc.Error{Code: "codex_send_guard", Message: i18n.T(l, "hub-send.guard_need_id"), Data: json.RawMessage(`{"delivered":"none"}`)})
		return
	}
	if apply, _ := p["apply_switch"].(bool); id != "" && known && !assistantConv && todoID == "" && !fresh && !apply &&
		personSent(r.Context()) {
		// The owner's message to an Agent the hub lists (#10661), from a person's own full device: the row draws a held
		// one as the owner's bubble and only a full device can Retry or Delete it. Not a to-do's hand-off, an Agent's
		// first prompt or a launcher switch: those are decided now, not replayed later. It never overtakes messages held
		// for the Agent (NodeCall.Ordered: the manager refuses it, nothing typed, while they wait). From a client that
		// draws a held message it may be held itself while the computer is away, answered held instead of offline
		// (deliverOnce); one that does not would take 202 "later" for sent.
		holds := !strict && h.requestWants(r, featureAgentMessageHold)
		if terminal {
			holds = requestDeclares(r, featureAgentMessageHold)
		}
		if holds {
			ctx = withHold(ctx, l)
		} else {
			ctx = withOrdered(ctx)
		}
	}
	modelSent := func(status int) { // the picked model ran: the manager may remember it
		if status == http.StatusOK && picked != "" {
			launcher, _ := p["launcher"].(string)
			h.modelUsed(h.sessionOwner(m.cfg.ID, sid), m.cfg.ID, launcher, picked)
		}
	}
	if id == "" {
		status, body, outcome := h.deliverOnce(ctx, m, p)
		body = withLauncherNote(status, body, note)
		if assistantConv {
			h.conversationSent(m.cfg.ID, sid, "", status, body, outcome)
		}
		modelSent(status)
		if status == http.StatusOK && fresh {
			h.fresh.done(m.cfg.ID, sid)
		}
		if status == http.StatusOK && todoID != "" {
			h.linkSentTodo(ctx, m, todoID, sid, body)
		}
		writeRaw(w, status, body)
		return
	}
	f := &sendFlight{}
	if external && h.store == nil {
		f.status, f.body = callErrBytes(l, &rpc.Error{Code: "codex_send_guard", Message: i18n.T(l, "hub-send.guard_no_record"), Data: json.RawMessage(`{"delivered":"none"}`)})
		writeRaw(w, f.status, f.body)
		return
	}
	state := ""
	if h.store != nil {
		var err error
		if state, err = h.store.ClaimSend(ctx, id, m.cfg.ID, sid); err != nil {
			if external || strict {
				if strict {
					writeErrCode(w, http.StatusServiceUnavailable, "receipt_unavailable", errors.New("The delivery receipt store is not available"))
					return
				}
				f.status, f.body = callErrBytes(l, &rpc.Error{Code: "codex_send_guard", Message: i18n.T(l, "hub-send.guard_no_record"), Data: json.RawMessage(`{"delivered":"none"}`)})
				writeRaw(w, f.status, f.body)
				return
			}
			h.logf("send %s: %v", id, err) // no record: the send still goes, without the guard
		}
	}
	switch state {
	case sendDelivered:
		if strict {
			// This record is keyed by message ID alone. Only withClientOp can replay a
			// positive receipt bound to the same pairing, payload and exact target.
			f.status, f.body = callErrBytes(l, unknownDelivery(l, "hub-send.lost_before"))
		} else {
			f.status, f.body = http.StatusOK, withLauncherNote(http.StatusOK, []byte("{}\n"), note)
		}
	case sendSending, sendUnknown: // an earlier hub or connection was sending it and never learned the outcome
		f.status, f.body = callErrBytes(l, unknownDelivery(l, "hub-send.lost_before"))
	case sendLater: // its manager keeps it and sends it by itself
		f.status, f.body = laterBody(nil)
	default:
		var outcome string
		f.status, f.body, outcome = h.deliverOnce(ctx, m, p)
		if strict && f.status == http.StatusOK {
			if outcome == sendDelivered && annotationSendConfirmed(f.body, m.cfg.ID, sid) {
				f.body, _ = json.Marshal(map[string]string{"delivered": "yes", "machine_id": m.cfg.ID, "session_id": sid})
			} else {
				outcome = sendUnknown // a deferred or ambiguous result cannot clear the browser draft
				f.status, f.body = callErrBytes(l, unknownDelivery(l, "hub-send.lost_during"))
			}
		}
		f.body = withLauncherNote(f.status, f.body, note)
		if assistantConv {
			h.conversationSent(m.cfg.ID, sid, id, f.status, f.body, outcome)
		}
		keepCode := errorCodeOf(f.body)
		// A conversation at work whose task-follow-up role changed, or one that is compacting its context, refuses
		// the message (nothing typed): it waits for the work or compaction to end instead of answering the owner
		// "try again later" (assistantwire.CodeConversationBusy, assistantwire.CodeConversationCompacting).
		busy := f.status == http.StatusConflict && (keepCode == assistantwire.CodeConversationBusy || keepCode == assistantwire.CodeConversationCompacting)
		if !strict && assistantConv && (outcome == sendUnknown || f.status >= http.StatusInternalServerError || busy) && asSent != nil {
			// Nothing was typed, or the connection ended before the outcome was known: the manager keeps the message,
			// sends it again in the first case and only looks for it in the second (the owner decides when it is not
			// found), and the app is told it is kept (#10194, #10503, #10669).
			if outcome == sendUnknown {
				keepCode = assistantwire.CodeDeliveryUnknown
			}
			if status, body, ok := h.keepUndeliveredWithBody(context.WithoutCancel(ctx), m, sid, asSent, keepCode, apierr.Reason(f.body), f.body); ok {
				f.status, f.body, outcome = status, body, sendLater
			}
		} else if f.status == http.StatusConflict && apierr.IsNodeBusyRefusal(keepCode) {
			// A busy or compacting refusal goes back to the app as an error: say why it was not kept (#25317).
			h.logf("send to %s/%s: %s refusal not kept (strict=%v assistant=%v message=%v)", m.cfg.ID, sid, keepCode, strict, assistantConv, asSent != nil)
		}
		if f.status == http.StatusOK && outcome == sendDelivered {
			shareTurnDelivered = true
		}
		if h.store != nil {
			commit := context.WithoutCancel(ctx)
			recorded, err := h.settleProjectReviewOwner(commit, r, m.cfg.ID, sid, id, outcome, indirect)
			if recorded && err != nil {
				// The receipt outranks the review notice: left in "sending", a retry of this id would be answered
				// "unknown" and a later drain could type the text again. Settle it alone; the notice is lost.
				h.logf("send %s: project review owner input not queued: %v", id, err)
			}
			if !recorded || err != nil {
				err = h.store.SettleSend(commit, id, outcome)
			}
			if err != nil {
				h.logf("send %s: %v", id, err)
			}
		}
	}
	modelSent(f.status)
	if f.status == http.StatusOK && fresh {
		h.fresh.done(m.cfg.ID, sid)
	}
	if f.status == http.StatusOK && todoID != "" {
		h.linkSentTodo(ctx, m, todoID, sid, f.body)
	}
	writeRaw(w, f.status, f.body)
}

// linkSentTodo links a todo to the session its message went to: a Codex that waited for its first message answers
// with the thread that message began (node/codex_waiting.go), and that thread is the todo's from now on.
func (h *Hub) linkSentTodo(ctx context.Context, m *Machine, todoID, sid string, body []byte) {
	var reply struct {
		Session *proto.Session `json:"session"`
	}
	var title, cwd, agent string
	if json.Unmarshal(body, &reply) == nil && reply.Session != nil && reply.Session.SessionID != "" {
		sid = reply.Session.SessionID
		title, cwd, agent = reply.Session.Title, reply.Session.Cwd, reply.Session.Agent
	}
	if s, ok := m.session(sid); ok {
		title, cwd, agent = s.Title, s.Cwd, s.Agent
	}
	if _, err := h.asst().TodoLink(ctx, assistantwire.TodoLinkParams{TodoID: todoID, MachineID: m.cfg.ID, SessionID: sid,
		Title: title, Cwd: cwd, Agent: agent}); err != nil {
		h.logf("sendMessage: link todo %s for %s/%s failed: %v", todoID, m.cfg.ID, sid, err)
	}
}

// deliverOnce asks the node to send and says what became of it: delivered, unknown (it may have been typed), or ""
// (nothing typed: refused, offline, failed before typing).
func (h *Hub) deliverOnce(ctx context.Context, m *Machine, p map[string]any) (int, []byte, string) {
	var out json.RawMessage
	sendTimingOf(ctx).mark("dispatch_started", true)
	sid, _ := p["session_id"].(string)
	sentAt := time.Now()
	if sid != "" {
		// Arm before calling the node so fast streaming deltas emitted while session.send is still
		// in flight are captured; definitive non-delivery or queued responses disarm below.
		h.ttft.Arm(m.cfg.ID, sid, sentAt)
	}
	err := m.call(ctx, "session.send", p, &out)
	sendTimingOf(ctx).mark("node_returned", err == nil)
	switch outcome := sendOutcome(err); {
	case err == nil:
		if sid != "" && sendReturnedQueued(out) {
			h.ttft.Disarm(m.cfg.ID, sid, sentAt)
		}
		if len(out) == 0 {
			out = json.RawMessage("{}")
		}
		return http.StatusOK, append(out, '\n'), outcome
	case rpcCodeOf(err) == devicewire.CodeHeld && holdOf(ctx) != nil:
		if sid != "" {
			h.ttft.Disarm(m.cfg.ID, sid, sentAt)
		}
		// The machine's manager holds it until the computer is back (withHold, #10661): nothing was typed, it goes by
		// itself, and a retry of the id is answered as kept (sendLater). Only for a send that asked to be held: any other
		// held answer is an ordinary refusal, never a kept message its client cannot draw.
		status, body := heldBody(err)
		return status, body, sendLater
	case outcome == sendUnknown && !hasDelivered(err):
		l := h.contextLang(ctx)
		status, body := callErrBytesOnMachine(l, m.name(), unknownDelivery(l, "hub-send.lost_during"))
		return status, body, outcome
	default:
		if sid != "" && outcome == "" {
			h.ttft.Disarm(m.cfg.ID, sid, sentAt)
			err = m.withSendDialog(ctx, sid, err)
		}
		if outcome == "" && errors.Is(err, errManagerOffline) {
			rec := &bufferedResponse{header: http.Header{}, lang: h.contextLang(ctx)}
			writeSendAssistantErr(apierr.WithMachine(rec, m.name()), nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()})
			return rec.status, rec.body.Bytes(), outcome
		}
		status, body := callErrBytesOnMachine(h.contextLang(ctx), m.name(), apierr.OnMachine(err, m.name())) // claude_missing on "<name>'s MacBook"
		return status, body, outcome
	}
}

// withSendDialog adds the terminal addressed by this send without replacing a target reported by the node.
func (m *Machine) withSendDialog(ctx context.Context, sid string, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != screen.DialogOpen {
		return err
	}
	var data map[string]any
	if len(re.Data) != 0 && json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	if sidTarget, _ := data["session_id"].(string); sidTarget != "" && sidTarget != sid {
		return err
	}
	if midTarget, _ := data["machine_id"].(string); midTarget != "" && midTarget != m.cfg.ID {
		return err
	}
	if row, ok := m.session(sid); ok && row.Capabilities != nil && !row.Capabilities.Terminal {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	data["machine_id"], data["session_id"] = m.cfg.ID, sid
	// Some hosts refuse without a title. Only a full device can request a fresh look at the visible terminal.
	if title, _ := data["dialog"].(string); strings.TrimSpace(title) == "" && principalOf(ctx).Role == roleFull {
		if title = m.sendDialogHead(ctx, sid); title != "" {
			data["dialog"] = title
		}
	}
	raw, marshalErr := json.Marshal(data)
	if marshalErr != nil {
		return err
	}
	return &rpc.Error{Code: re.Code, Message: re.Message, Data: raw}
}

func (m *Machine) sendDialogHead(ctx context.Context, sid string) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var out struct {
		Text string `json:"text"`
	}
	if err := m.call(ctx, "session.screen", map[string]any{"session_id": sid, "lines": 60}, &out); err != nil {
		return ""
	}
	var title string
	switch s := screen.ReadCodex(out.Text); s.View {
	case screen.CodexApproval:
		title = s.Approval.Title
	case screen.CodexQuestion:
		title = s.Question.Question
	default:
		title = cmp.Or(screen.CodexDialogHead(out.Text), screen.DialogHead(screen.Plain(out.Text)))
	}
	if runes := []rune(title); len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return title
}

func sendReturnedQueued(out json.RawMessage) bool {
	if len(out) == 0 {
		return false
	}
	var flag struct {
		Queued bool `json:"queued"`
	}
	return json.Unmarshal(out, &flag) == nil && flag.Queued
}

// conversationSent tells the conversation's manager how an app's message to it went, delivered or not (the north
// star's availability, docs/assistant/north-star.md): only a send that ran, not a retry answered from its record. It
// names the message by its client_msg_id id ("" none), which its manager settles a direction's notes block by (#11392).
func (h *Hub) conversationSent(mid, sid, id string, status int, body []byte, outcome string) {
	r := assistantwire.ConversationSent{MachineID: mid, SessionID: sid, Outcome: assistantwire.ConversationFailed, ClientMsgID: id}
	switch {
	case status == http.StatusOK:
		r.Outcome = assistantwire.ConversationDelivered
	case outcome == sendUnknown:
		r.Outcome = assistantwire.ConversationUnknown
	default:
		var e struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		r.Code, r.Error = e.Code, cmp.Or(e.Detail, e.Error)
	}
	h.asstOf(h.sessionOwner(mid, sid)).notify(assistantwire.EventConversationSent, r)
}

// sendOutcome reads a node call's error: what may have reached the terminal.
func sendOutcome(err error) string {
	if err == nil {
		return sendDelivered
	}
	if errors.Is(err, errOffline) {
		return ""
	}
	var re *rpc.Error
	if errors.As(err, &re) { // the node answered: it marks failures after typing began
		var d struct {
			Delivered string `json:"delivered"`
		}
		_ = json.Unmarshal(re.Data, &d)
		if d.Delivered == sendUnknown || re.Code == devicewire.CodeDeadline && d.Delivered != "none" {
			return sendUnknown
		}
		return ""
	}
	// No answer (the connection closed, the deadline passed): the node had the request and may have typed it.
	return sendUnknown
}

func hasDelivered(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && bytes.Contains(re.Data, []byte(`"delivered"`))
}

// unknownDelivery says, in l, why (a hub-send key) the outcome is unknown.
func unknownDelivery(l i18n.Lang, why string) error {
	return &rpc.Error{Message: i18n.T(l, "hub-send.unknown", i18n.Args{"why": i18n.T(l, why)}), Data: json.RawMessage(`{"delivered":"unknown"}`)}
}

// callErrBytes is callErr's response as bytes, so waiting retries can get the same one.
// callErrBytes is what callErr answers for err, in language l (coded refusals are explained in it, apierr.Call).
func callErrBytes(l i18n.Lang, err error) (int, []byte) {
	return callErrBytesOnMachine(l, "", err)
}

func callErrBytesOnMachine(l i18n.Lang, machine string, err error) (int, []byte) {
	rec := &bufferedResponse{header: http.Header{}, lang: l}
	callErrNoRequest(apierr.WithMachine(rec, machine), err)
	return rec.status, rec.body.Bytes()
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
	lang   i18n.Lang
}

func (b *bufferedResponse) Lang() i18n.Lang { return b.lang } // i18n.Carrier

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedResponse) WriteHeader(code int)        { b.status = code }

// writeRaw writes a send's answer, which the hub built itself (callErrBytes, laterBody) or a node returned (a 200): a
// server error's is the hub's own error, noted for its request line (apierr.NoteError) as WriteBody would.
func writeRaw(w http.ResponseWriter, status int, body []byte) {
	var e map[string]any
	if status >= 500 && json.Unmarshal(body, &e) == nil {
		apierr.NoteError(w, status, e)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// resumesWithoutLauncher: a message to this session resumes it (it is not running) and nothing on its machine says
// which launcher it ran with (started outside Persona, no launcher matches its base URL and model). The node would
// fall back to plain claude, which may not be signed in there (node/sendsafe.go resumeLauncher).
func resumesWithoutLauncher(s proto.Session) bool {
	return s.Status == proto.StatusOffline && s.Launcher == "" && !s.Assistant && s.SourceKind == "" &&
		(s.Agent == "" || s.Agent == "claude")
}

// keepableMessage is the app's message as it came, for keepUndelivered: what a later send runs SendParams on again.
func keepableMessage(p map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"text", "images", "launcher", "model", "effort", "client_msg_id"} {
		if v, ok := p[k]; ok {
			out[k] = v
		}
	}
	return out
}

func parseBackgroundTasksBlocker(body []byte) (proto.UndeliveredBlocker, []proto.BlockingBackgroundTask, int) {
	if len(body) == 0 {
		return "", nil, 0
	}
	var detail struct {
		Reason               assistantwire.BusyReason       `json:"reason"`
		BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
		BackgroundTasksCount int                            `json:"background_tasks_count"`
	}
	if json.Unmarshal(body, &detail) != nil || detail.Reason != assistantwire.BusyReasonBackgroundTasks {
		return "", nil, 0
	}
	count := detail.BackgroundTasksCount
	if count < len(detail.BackgroundTasks) {
		count = len(detail.BackgroundTasks)
	}
	return proto.UndeliveredBlockerBackgroundTasks, detail.BackgroundTasks, count
}

// keepUndelivered hands the owner's message to conversation sid that could not go in to the conversation's manager,
// which keeps it and sends it again by itself (assistant.keep_undelivered, #10194), and makes the app's answer: 202
// {"delivered":"later","undelivered":{…}}. False when the manager did not keep it (away, an older one, refused): the
// app then gets the failure as before.
func (h *Hub) keepUndelivered(ctx context.Context, m *Machine, sid string, msg map[string]any, code, why string) (int, []byte, bool) {
	return h.keepUndeliveredWithBody(ctx, m, sid, msg, code, why, nil)
}

func (h *Hub) keepUndeliveredWithBody(ctx context.Context, m *Machine, sid string, msg map[string]any, code, why string, errBody []byte) (int, []byte, bool) {
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tried := time.Time{}
	if code == assistantwire.CodeDeliveryUnknown {
		tried = sendTimingOf(ctx).start
	}
	p := principalOf(ctx)
	originDev := originDeviceID(ctx)
	credential := ""
	if p.Role == roleFull || p.Role == roleAnswer {
		credential = p.ID
	}
	if credential == "" && originDev != "" {
		credential = originDev
	}
	var blocker proto.UndeliveredBlocker
	var bgTasks []proto.BlockingBackgroundTask
	var bgCount int
	if code == assistantwire.CodeConversationBusy {
		blocker, bgTasks, bgCount = parseBackgroundTasksBlocker(errBody)
	}
	res, err := callAssistant(kctx, h.asstOf(h.sessionOwner(m.cfg.ID, sid)), assistantwire.KeepUndeliveredMethod, assistantwire.KeepUndeliveredParams{
		MachineID: m.cfg.ID, SessionID: sid, Params: msg, Human: personSent(ctx), Lang: string(h.contextLang(ctx)), Code: code, Error: why, TriedAt: tried,
		CredentialID: credential, OriginDeviceID: wireids.DeviceID(originDev),
		Blocker: blocker, BackgroundTasks: bgTasks, BackgroundTasksCount: bgCount,
	})
	if err != nil || res.Undelivered == nil {
		h.logf("send to %s/%s: not kept for later: %v", m.cfg.ID, sid, err)
		return 0, nil, false
	}
	status, body := laterBody(res.Undelivered)
	return status, body, true
}

// laterBody is the answer to a message its manager keeps to send later; kept is nil for a retry answered from the
// send record (the row's undelivered list says the rest).
func laterBody(kept *proto.UndeliveredMessage) (int, []byte) {
	out := map[string]any{"delivered": sendLater}
	if kept != nil {
		out["undelivered"] = kept
	}
	b, _ := json.Marshal(out)
	return http.StatusAccepted, append(b, '\n')
}

// featureAgentMessageHold is what a client declares (client_hello's features, or X-Persona-Features on the request) when
// it draws a message held for an Agent on its row (proto.UndeliveredMessage.Computer); the hub lists the same name in
// proto.Features.
const featureAgentMessageHold = "agent_message_hold"

// holdKey marks the owner's message to an Agent (#10661): a heldSend, which busNode.Call puts on its session.send.
type holdKey struct{}

// heldSend is holdKey's mark: the message goes after any held for its Agent (NodeCall.Ordered), and, when hold, its
// manager may hold it while the computer is away, its answer worded in lang (NodeCall.Hold).
type heldSend struct {
	hold bool
	lang i18n.Lang
}

// withOrdered marks ctx's session.send as one that never overtakes messages held for its Agent.
func withOrdered(ctx context.Context) context.Context {
	return context.WithValue(ctx, holdKey{}, heldSend{})
}

// withHold is withOrdered for a message its manager may hold itself, its answer worded in l.
func withHold(ctx context.Context, l i18n.Lang) context.Context {
	return context.WithValue(ctx, holdKey{}, heldSend{hold: true, lang: l})
}

// orderedOf is the NodeCall.Ordered of ctx's session.send: whether withOrdered or withHold marked it.
func orderedOf(ctx context.Context) bool {
	_, ok := ctx.Value(holdKey{}).(heldSend)
	return ok
}

// holdOf is the NodeCall.Hold of ctx's session.send: nil unless withHold marked it.
func holdOf(ctx context.Context) *devicewire.Hold {
	m, ok := ctx.Value(holdKey{}).(heldSend)
	if !ok || !m.hold {
		return nil
	}
	return &devicewire.Hold{Lang: string(m.lang)}
}

// heldBody is the answer to a message the machine's manager holds (devicewire.CodeHeld): laterBody with the held
// message as its row shows it.
func heldBody(err error) (int, []byte) {
	var held devicewire.HeldAnswer
	var re *rpc.Error
	if errors.As(err, &re) {
		_ = json.Unmarshal(re.Data, &held)
	}
	return laterBody(held.Undelivered)
}

// writeSendAssistantErr answers an assistant error during sendMessageOnce / todoHandoff (before ClaimSend and
// deliverOnce touch a node): 503 assistant_offline explicitly states delivered:"none" and retryable:true so clients
// know nothing was sent and can safely retry once the assistant is back.
func writeSendAssistantErr(w http.ResponseWriter, r *http.Request, err error) {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeAssistantOffline {
		body := apierr.CodeBody(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		body["delivered"] = "none"
		body["retryable"] = true
		apierr.AttachMachineUserMessage(w, body, "apierr-apierr.manager_offline_machine", "apierr-apierr.manager_offline")
		writeErrorBody(w, http.StatusServiceUnavailable, body)
		return
	}
	writeAssistantErr(w, r, err)
}

func rpcCodeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// errorCodeOf is an error answer's code ("" for none).
func errorCodeOf(body []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Code
}
