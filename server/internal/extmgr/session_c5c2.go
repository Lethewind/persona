package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Wave C5c2 private recording host ports (Tracking #36339). These methods ride the existing per-run session UDS and its
// grant rotation/revocation; they are not Hub HTTP routes. Each capability is a separate narrow interface so an
// Assistant build without a model, database or notification dependency exposes a stable 503 for exactly that method.
//
// The request and result shapes live in assistant/meetingbook, next to the Assistant adapter, and contain no
// map[string]any. The Manager only authenticates, validates the closed vocabulary and dispatches; it never becomes a
// recording-business implementation.

const (
	c5c2BodyMost       = 12 << 20
	c5c2TextMost       = 32 << 10
	c5c2NotesMost      = 32 << 10
	c5c2TitleMost      = 4 << 10
	c5c2RefMost        = 256
	c5c2MessageIDMost  = 256
	c5c2OccurrenceMost = 256
)

type c5c2ModelBackend interface {
	AssignedModel(ctx context.Context, req meetingbook.AssignedModelRequest) (assistantwire.ModelCompleteResult, error)
}

type c5c2BoundStartBackend interface {
	StartBound(ctx context.Context, req meetingbook.StartBoundRequest) (meetingbook.SessionRef, error)
}

type c5c2BoundSendBackend interface {
	SendBound(ctx context.Context, req meetingbook.SendBoundRequest) (meetingbook.BoundSendResult, error)
}

type c5c2BoundResolveBackend interface {
	ResolveBound(ctx context.Context, req meetingbook.ResolveBoundRequest) (meetingbook.ResolveBoundResult, error)
}

type c5c2RoomTurnBackend interface {
	ReadRoomTurn(ctx context.Context, req meetingbook.RoomTurnRequest) (meetingbook.RoomTurnResult, error)
}

type c5c2SourceTodoBackend interface {
	EnsureSourceTodo(ctx context.Context, req meetingbook.EnsureSourceTodoRequest) (meetingbook.EnsureSourceTodoResult, error)
}

type c5c2PolicyBackend interface {
	PolicySnapshot(ctx context.Context, req meetingbook.DomainRef) (meetingbook.PolicySnapshot, error)
}

type c5c2DeliverBackend interface {
	Deliver(ctx context.Context, req meetingbook.DeliverRequest) (meetingbook.DeliverResult, error)
}

// c5c2OwnerActions is the durable one-time owner-approval store. *db.DB implements it. A Manager without the store
// (unit harness) issues nothing and fails agent-mode consumption closed.
type c5c2OwnerActions interface {
	PutOwnerActionGrant(ctx context.Context, raw string, action db.RecordingOwnerAction) error
	ConsumeOwnerActionGrant(ctx context.Context, raw, recordingID, purpose, machineID, sessionID,
		extensionKey, generation string, now time.Time) (db.RecordingOwnerActionClaim, error)
}

// The production store must satisfy the grant port; this fails at compile time if the DB signature moves.
var _ c5c2OwnerActions = (*db.DB)(nil)

// c5c2Provider is the optional dedicated backend returned by a recording host provider. When absent the provider
// itself is asserted against the capability interfaces.
type c5c2Provider interface {
	HostC5c2Port() any
}

func (b *sessionBridge) setC5c2Backend(raw any) {
	b.c5c2Mu.Lock()
	b.c5c2 = raw
	b.c5c2Mu.Unlock()
}

func (b *sessionBridge) c5c2Backend() any {
	b.c5c2Mu.RLock()
	raw := b.c5c2
	b.c5c2Mu.RUnlock()
	return raw
}

func (b *sessionBridge) setC5c2ModelScope(check func(extID, scope string) bool) {
	b.c5c2Mu.Lock()
	b.c5c2Scope = check
	b.c5c2Mu.Unlock()
}

func (b *sessionBridge) setC5c2OwnerActions(store c5c2OwnerActions, binding func(string) (string, string)) {
	b.c5c2Mu.Lock()
	b.c5c2OwnerActions = store
	b.c5c2RunBinding = binding
	b.c5c2Mu.Unlock()
}

// ownerActionContext atomically consumes an owner-selected Agent grant and returns the context proof for the
// Assistant backend. Unknown, expired, replayed or differently bound refs are the same fail-closed invalid result.
func (b *sessionBridge) ownerActionContext(ctx context.Context, g *bridgeGrant, recordingID, machineID,
	sessionID, ref string) (context.Context, error) {
	b.c5c2Mu.RLock()
	store, binding := b.c5c2OwnerActions, b.c5c2RunBinding
	b.c5c2Mu.RUnlock()
	if ref == "" {
		return ctx, meetingbook.ErrOwnerActionRequired
	}
	if store == nil || binding == nil || g == nil {
		return ctx, meetingbook.ErrOwnerActionInvalid
	}
	extKey, generation := binding(g.extID)
	if generation == "" {
		return ctx, meetingbook.ErrOwnerActionInvalid
	}
	claim, err := store.ConsumeOwnerActionGrant(ctx, ref, recordingID, db.RecordingOwnerActionPurposeHandoff,
		machineID, sessionID, extKey, generation, time.Now().UTC())
	if err != nil {
		if errors.Is(err, db.ErrRecordingOwnerActionInvalid) {
			return ctx, meetingbook.ErrOwnerActionInvalid
		}
		return ctx, err
	}
	return meetingbook.WithConsumedOwnerAction(ctx, meetingbook.ConsumedOwnerAction{
		ApproverDevice: claim.ApproverDevice, Purpose: claim.Purpose, RecordingID: claim.RecordingID,
		MachineID: claim.MachineID, SessionID: claim.SessionID,
	}), nil
}

func (b *sessionBridge) c5c2ModelsGranted(extID string) bool {
	b.c5c2Mu.RLock()
	check := b.c5c2Scope
	b.c5c2Mu.RUnlock()
	// No live registry check (unit harness or a Manager without extensions) fails closed. Production always installs
	// the check from h.extensions.reg after the registry is constructed.
	return check != nil && check(extID, extension.ScopeModels)
}

// installSessionC5c2 binds the current Assistant provider and the live models-scope check to the session listener.
func (h *Manager) installSessionC5c2(session *sessionBridge, provider captureHostProvider) {
	if session == nil {
		return
	}
	var raw any = provider
	if dedicated, ok := provider.(c5c2Provider); ok {
		raw = dedicated.HostC5c2Port()
	}
	session.setC5c2Backend(raw)
	session.setC5c2OwnerActions(h.recordingOwnerActionStore(), h.c5c2RunBinding)
	session.setC5c2ModelScope(func(extID, scope string) bool {
		if h == nil || h.extensions == nil {
			return false
		}
		h.extensions.mu.Lock()
		reg := h.extensions.reg
		h.extensions.mu.Unlock()
		return reg != nil && reg.HubScopeGranted(extID, scope)
	})
}

func (b *sessionBridge) registerC5c2Routes(mux *http.ServeMux) {
	for path, handle := range map[string]http.HandlerFunc{
		"/session/assigned-model":     b.handleC5c2AssignedModel,
		"/session/bound/start":        b.handleC5c2BoundStart,
		"/session/bound/send":         b.handleC5c2BoundSend,
		"/session/bound/resolve":      b.handleC5c2BoundResolve,
		"/session/room/turn/result":   b.handleC5c2RoomTurnResult,
		"/session/source-todo/ensure": b.handleC5c2SourceTodoEnsure,
		"/session/policy-snapshot":    b.handleC5c2PolicySnapshot,
		"/session/deliver":            b.handleC5c2Deliver,
	} {
		mux.HandleFunc(path, handle)
	}
}

// authorizeC5c2 requires a live grant issued to the approved recording consumer. Other extensions are rejected even
// when the bridge was started with them as consumers for the older session methods.
func (b *sessionBridge) authorizeC5c2(w http.ResponseWriter, r *http.Request) (*bridgeGrant, bool) {
	g, ok := b.authorize(w, r)
	if !ok {
		return nil, false
	}
	if g.extID != recordingExtensionID {
		writeDomainBridgeError(w, http.StatusForbidden, "forbidden", "this host port belongs to the recording extension")
		return nil, false
	}
	return g, true
}

func decodeC5c2Request(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, c5c2BodyMost+1)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeDomainBridgeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "host-port request exceeds the transport limit")
		} else {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON host-port request or unknown field")
		}
		return false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "one JSON value per request")
		return false
	}
	return true
}

func c5c2Required(value string) bool {
	return strings.TrimSpace(value) != ""
}

func c5c2Bounded(value string, limit int) bool {
	return len(value) <= limit && !strings.ContainsRune(value, 0)
}

func validC5c2Domain(ref meetingbook.DomainRef) bool {
	return c5c2Required(ref.RecordingID) && c5c2Bounded(ref.RecordingID, c5c2RefMost)
}

func validC5c2Session(ref meetingbook.SessionRef) bool {
	return c5c2Required(ref.MachineID) && c5c2Bounded(ref.MachineID, c5c2RefMost) &&
		c5c2Required(ref.SessionID) && c5c2Bounded(ref.SessionID, c5c2RefMost)
}

// validC5c2Mode applies the closed mode set and the owner-action requirement for an arbitrary selected Agent. The
// opaque ref is only transported to the backend; this layer never interprets or mints it.
func validC5c2Mode(mode, ownerActionRef string) bool {
	switch mode {
	case meetingbook.BoundModeMain, meetingbook.BoundModeRoom, meetingbook.BoundModeFollowup:
		return ownerActionRef == ""
	case meetingbook.BoundModeAgent:
		return c5c2Required(ownerActionRef) && c5c2Bounded(ownerActionRef, c5c2RefMost)
	default:
		return false
	}
}

func validC5c2Message(text, clientMessageID string, imageCount int) bool {
	if !c5c2Bounded(text, c5c2TextMost) || !c5c2Bounded(clientMessageID, c5c2MessageIDMost) {
		return false
	}
	if !c5c2Required(clientMessageID) || imageCount > 8 {
		return false
	}
	if strings.TrimSpace(text) == "" && imageCount == 0 {
		return false
	}
	return true
}

func writeC5c2BackendError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, meetingbook.ErrHostPortUnavailable):
		writeDomainBridgeError(w, http.StatusServiceUnavailable, "unsupported", "this Assistant build has no live implementation of the requested host port")
	case errors.Is(err, meetingbook.ErrOwnerActionRequired):
		writeDomainBridgeError(w, http.StatusForbidden, "owner_action_required", "this action needs a fresh owner confirmation")
	case errors.Is(err, meetingbook.ErrOwnerActionInvalid):
		writeDomainBridgeError(w, http.StatusForbidden, "owner_action_invalid", "the owner confirmation is expired, already used or bound to another resource")
	case errors.Is(err, meetingbook.ErrBoundTargetForbidden):
		writeDomainBridgeError(w, http.StatusForbidden, "forbidden", "the session is not bound to this recording and mode")
	case errors.Is(err, meetingbook.ErrRoomTurnPending):
		writeDomainBridgeError(w, http.StatusConflict, "turn_pending", "the exact room turn has not settled")
	case errors.Is(err, meetingbook.ErrRoomTurnEvidence):
		writeDomainBridgeError(w, http.StatusConflict, "turn_evidence_invalid", "the room turn can no longer be identified safely")
	case errors.Is(err, meetingbook.ErrRoomTurnUnavailable):
		writeDomainBridgeError(w, http.StatusServiceUnavailable, "room_turn_unavailable", "the room turn state could not be read")
	case errors.Is(err, meetingbook.ErrRoomTurnSendUnknown):
		writeDomainBridgeError(w, http.StatusConflict, "turn_send_unknown", "the room send outcome is unknown and must not be repeated")
	case errors.Is(err, meetingbook.ErrSourceTodoBindingInvalid):
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_prior_todo", "prior_todo_id is not the deterministic id of this recording action")
	case errors.Is(err, lifecycle.ErrSourceTodoInvalid):
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "the source to-do is invalid")
	case errors.Is(err, lifecycle.ErrSourceTodoStoreUnavailable):
		writeDomainBridgeError(w, http.StatusServiceUnavailable, "unsupported", "this Assistant has no to-do store")
	default:
		var rpcErr *rpc.Error
		if errors.As(err, &rpcErr) {
			status := http.StatusBadGateway
			switch rpcErr.Code {
			case bus.CodeInvalidParams, assistantwire.CodeBadRequest:
				status = http.StatusBadRequest
			case assistantwire.CodeModelUnavailable, assistantwire.CodeModelPaused:
				status = http.StatusServiceUnavailable
			case assistantwire.CodeModelRefused:
				status = http.StatusUnprocessableEntity
			}
			writeDomainBridgeError(w, status, rpcErr.Code, rpcErr.Message)
			return
		}
		writeSessionBackendError(w, err)
	}
}

func c5c2Unsupported(w http.ResponseWriter) {
	writeDomainBridgeError(w, http.StatusServiceUnavailable, "unsupported", "this host port is not supported by the current Assistant")
}

func (b *sessionBridge) handleC5c2AssignedModel(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	g, ok := b.authorizeC5c2(w, r)
	if !ok {
		return
	}
	var req meetingbook.AssignedModelRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	purpose, ok := meetingbook.AssignedModelPurpose(req.Slot)
	if !ok {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_slot", "slot must be minutes, compress, title or answer")
		return
	}
	if len(req.Input.Models) != 0 || len(req.Input.Candidates) != 0 {
		writeDomainBridgeError(w, http.StatusBadRequest, "model_override_refused", "the host assigns the model; models and candidates are not accepted")
		return
	}
	// Label only describes the call in the host's log line. Never let a supplied label stand in for a purpose.
	req.Input.Label = purpose
	if len(req.Input.Messages) == 0 {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "input.messages is required")
		return
	}
	backend, ok := b.c5c2Backend().(c5c2ModelBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	if !b.c5c2ModelsGranted(g.extID) {
		writeDomainBridgeError(w, http.StatusForbidden, "scope_required", "the recording extension needs the models scope")
		return
	}
	out, err := backend.AssignedModel(r.Context(), req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

func (b *sessionBridge) handleC5c2BoundStart(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	g, ok := b.authorizeC5c2(w, r)
	if !ok {
		return
	}
	var req meetingbook.StartBoundRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	if !validC5c2Domain(req.DomainRef) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "domain_ref.recording_id is required and bounded")
		return
	}
	if !validC5c2Mode(req.Mode, req.OwnerActionRef) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_mode", "mode must be main, room, followup or agent; agent needs owner_action_ref and other modes reject it")
		return
	}
	if !validC5c2Message(req.Text, req.ClientMessageID, len(req.Images)) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "text or images and a bounded client_message_id are required")
		return
	}
	ctx := r.Context()
	if req.Mode == meetingbook.BoundModeRoom {
		ctx = meetingbook.WithRoomTurnRun(ctx, strconv.FormatUint(g.seq, 10))
	}
	if req.Mode == meetingbook.BoundModeAgent {
		var err error
		ctx, err = b.ownerActionContext(ctx, g, req.DomainRef.RecordingID, "", "", req.OwnerActionRef)
		if err != nil {
			writeC5c2BackendError(w, err)
			return
		}
	}
	backend, ok := b.c5c2Backend().(c5c2BoundStartBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	out, err := backend.StartBound(ctx, req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	if !validC5c2Session(out) {
		writeSessionBackendError(w, errors.New("backend returned an invalid session reference"))
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

func (b *sessionBridge) handleC5c2BoundSend(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	g, ok := b.authorizeC5c2(w, r)
	if !ok {
		return
	}
	var req meetingbook.SendBoundRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	if !validC5c2Domain(req.DomainRef) || !validC5c2Session(req.Target) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "domain_ref and target machine_id/session_id are required and bounded")
		return
	}
	if !validC5c2Mode(req.Mode, req.OwnerActionRef) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_mode", "mode must be main, room, followup or agent; agent needs owner_action_ref and other modes reject it")
		return
	}
	if !validC5c2Message(req.Text, req.ClientMessageID, len(req.Images)) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "text or images and a bounded client_message_id are required")
		return
	}
	ctx := r.Context()
	if req.Mode == meetingbook.BoundModeRoom {
		ctx = meetingbook.WithRoomTurnRun(ctx, strconv.FormatUint(g.seq, 10))
	}
	if req.Mode == meetingbook.BoundModeAgent {
		var err error
		ctx, err = b.ownerActionContext(ctx, g, req.DomainRef.RecordingID, req.Target.MachineID,
			req.Target.SessionID, req.OwnerActionRef)
		if err != nil {
			writeC5c2BackendError(w, err)
			return
		}
	}
	backend, ok := b.c5c2Backend().(c5c2BoundSendBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	out, err := backend.SendBound(ctx, req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	switch out.State {
	case meetingbook.BoundDeliverySent, meetingbook.BoundDeliveryNotSent, meetingbook.BoundDeliveryUnknown:
	default:
		writeSessionBackendError(w, errors.New("backend returned an unknown delivery state"))
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

func (b *sessionBridge) handleC5c2RoomTurnResult(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	g, ok := b.authorizeC5c2(w, r)
	if !ok {
		return
	}
	var req meetingbook.RoomTurnRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	if !validC5c2Domain(req.DomainRef) || !validC5c2Session(req.Target) ||
		!c5c2Required(req.ClientMessageID) || !c5c2Bounded(req.ClientMessageID, c5c2MessageIDMost) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "domain_ref, target and a bounded client_message_id are required")
		return
	}
	backend, ok := b.c5c2Backend().(c5c2RoomTurnBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	ctx := meetingbook.WithRoomTurnRun(r.Context(), strconv.FormatUint(g.seq, 10))
	out, err := backend.ReadRoomTurn(ctx, req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	if len(out.Sources) > 6 {
		out.Sources = out.Sources[:6]
	}
	writeSessionResult(w, http.StatusOK, out)
}

func (b *sessionBridge) handleC5c2BoundResolve(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorizeC5c2(w, r); !ok {
		return
	}
	var req meetingbook.ResolveBoundRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	if !validC5c2Domain(req.DomainRef) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "domain_ref.recording_id is required and bounded")
		return
	}
	if req.Expected != nil && !validC5c2Session(*req.Expected) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "expected machine_id and session_id are required together")
		return
	}
	backend, ok := b.c5c2Backend().(c5c2BoundResolveBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	out, err := backend.ResolveBound(r.Context(), req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	switch out.State {
	case meetingbook.BoundResolveFound:
		if out.Session == nil || !validC5c2Session(*out.Session) {
			writeSessionBackendError(w, errors.New("found resolve result has no session"))
			return
		}
	case meetingbook.BoundResolveAbsent, meetingbook.BoundResolveUnknown:
		out.Session = nil
	default:
		writeSessionBackendError(w, errors.New("backend returned an unknown resolve state"))
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

func validC5c2DueDate(raw string) bool {
	if raw == "" {
		return true
	}
	_, err := time.Parse("2006-01-02", raw)
	return err == nil
}

func (b *sessionBridge) handleC5c2SourceTodoEnsure(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorizeC5c2(w, r); !ok {
		return
	}
	var req meetingbook.EnsureSourceTodoRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	req.SourceRef = strings.TrimSpace(req.SourceRef)
	req.ItemKey = strings.TrimSpace(req.ItemKey)
	req.Title = strings.TrimSpace(req.Title)
	if !c5c2Required(req.SourceRef) || !c5c2Bounded(req.SourceRef, c5c2RefMost) ||
		req.Revision < 1 || !c5c2Required(req.ItemKey) || !c5c2Bounded(req.ItemKey, c5c2RefMost) ||
		!c5c2Required(req.Title) || !c5c2Bounded(req.Title, c5c2TitleMost) ||
		!c5c2Bounded(req.Notes, c5c2NotesMost) || !validC5c2DueDate(req.DueDate) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "source_ref, revision >= 1, item_key and title are required; notes and due_date are bounded")
		return
	}
	if req.PriorTodoID != "" {
		req.PriorTodoID = strings.TrimSpace(req.PriorTodoID)
		if !c5c2Bounded(req.PriorTodoID, c5c2RefMost) ||
			(!strings.HasPrefix(req.PriorTodoID, "todo_mtg_") && !strings.HasPrefix(req.PriorTodoID, "todo_day_")) {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_prior_todo", "prior_todo_id must be a legacy todo_mtg_ or todo_day_ id")
			return
		}
	}
	backend, ok := b.c5c2Backend().(c5c2SourceTodoBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	out, err := backend.EnsureSourceTodo(r.Context(), req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	switch out.State {
	case meetingbook.SourceTodoCreated, meetingbook.SourceTodoExisting, meetingbook.SourceTodoDeleted:
	default:
		writeSessionBackendError(w, errors.New("backend returned an unknown source-todo state"))
		return
	}
	if out.ID == "" {
		writeSessionBackendError(w, errors.New("backend returned an empty source-todo id"))
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

func (b *sessionBridge) handleC5c2PolicySnapshot(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorizeC5c2(w, r); !ok {
		return
	}
	var req meetingbook.DomainRef
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	if req.RecordingID != "" && !validC5c2Domain(req) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "recording_id must be bounded when supplied")
		return
	}
	backend, ok := b.c5c2Backend().(c5c2PolicyBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	out, err := backend.PolicySnapshot(r.Context(), req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

func validC5c2Destination(raw string) bool {
	switch raw {
	case meetingbook.DestinationPhone, meetingbook.DestinationFeishu, meetingbook.DestinationChannels:
		return true
	default:
		return false
	}
}

func (b *sessionBridge) handleC5c2Deliver(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorizeC5c2(w, r); !ok {
		return
	}
	var req meetingbook.DeliverRequest
	if !decodeC5c2Request(w, r, &req) {
		return
	}
	switch req.Kind {
	case meetingbook.DeliverMinutes, meetingbook.DeliverMinutesFailed, meetingbook.DeliverDayRecap, meetingbook.DeliverGuard:
	default:
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_kind", "kind must be minutes, minutes_failed, day_recap or guard")
		return
	}
	if !c5c2Required(req.OccurrenceKey) || !c5c2Bounded(req.OccurrenceKey, c5c2OccurrenceMost) ||
		!validC5c2Domain(req.DomainRef) || !c5c2Bounded(req.Title, c5c2TitleMost) ||
		!c5c2Bounded(req.Body, c5c2TextMost) || !c5c2Bounded(req.RecordingID, c5c2RefMost) ||
		!c5c2Bounded(req.Link, c5c2RefMost<<3) || !c5c2Bounded(req.RelatedKey, c5c2RefMost) {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "occurrence_key, domain_ref and bounded title/body/link fields are required")
		return
	}
	if len(req.Destinations) == 0 || len(req.Destinations) > 3 {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_destinations", "choose one or more of phone, feishu and channels")
		return
	}
	seen := map[string]bool{}
	for _, destination := range req.Destinations {
		if !validC5c2Destination(destination) || seen[destination] {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_destinations", "destinations must be unique and one of phone, feishu and channels")
			return
		}
		seen[destination] = true
	}
	backend, ok := b.c5c2Backend().(c5c2DeliverBackend)
	if !ok || backend == nil {
		c5c2Unsupported(w)
		return
	}
	out, err := backend.Deliver(r.Context(), req)
	if err != nil {
		writeC5c2BackendError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}
