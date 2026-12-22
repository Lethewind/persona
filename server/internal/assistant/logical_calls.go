package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type logicalRefusalError struct {
	code string
	rpc  *rpc.Error
}

func (e *logicalRefusalError) Error() string { return e.rpc.Error() }
func (e *logicalRefusalError) Unwrap() error { return e.rpc }

func (e *logicalRefusalError) RefusalCode() string { return e.code }

func isLogicalRefusal(err error, code string) bool {
	var re *logicalRefusalError
	return errors.As(err, &re) && re.code == code
}

func logicalRefusal(ctx context.Context, code string) error {
	wire := CodeBadRequest
	if code == "busy" {
		wire = assistantwire.CodeConversationBusy
	}
	data := json.RawMessage(`{"delivered":"none"}`)
	if code == "explicit_switch_required" {
		data = json.RawMessage(`{"delivered":"none","reason":"explicit_switch_required"}`)
	}
	return &logicalRefusalError{
		code: code,
		rpc:  &rpc.Error{Code: wire, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+code), Data: data},
	}
}

// logicalSwitchingReason is the reason a send refused while its conversation moves to another launcher carries
// (logicalSwitchingRefusal), so a client can say so instead of a generic "busy".
const logicalSwitchingReason = "switching"

// logicalSwitchInFlight loads the logical conversation once and returns it while its switch has not activated yet.
// It returns nil when the store holds no logical conversation, the row is missing or deleted, it has no switch, or
// its switch is already active.
func (s *Service) logicalSwitchInFlight(ctx context.Context, machine, id string) *db.LogicalConversation {
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return nil
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	if err != nil || c == nil || c.Deleted || c.Switch == nil || c.Switch.Phase == "active" {
		return nil
	}
	return c
}

// logicalSwitchUnderWay: machine's conversation id is a logical conversation whose switch has not activated yet.
func (s *Service) logicalSwitchUnderWay(ctx context.Context, machine, id string) bool {
	return s.logicalSwitchInFlight(ctx, machine, id) != nil
}

// logicalSwitchRefusalNow is the clock a switching refusal reads; it is a variable so deterministic tests can pin
// it instead of sleeping.
var logicalSwitchRefusalNow = time.Now

// logicalSwitchRefusalTarget is the optional target block of a switching refusal: only the fields the requested
// switch named. Every field omits itself when empty, and the block is absent entirely when none of them is set.
type logicalSwitchRefusalTarget struct {
	Launcher string `json:"launcher,omitempty"`
	Model    string `json:"model,omitempty"`
	Runtime  string `json:"runtime,omitempty"`
	Channel  string `json:"channel,omitempty"`
}

// logicalSwitchRefusalTargetFrom parses either a regular switch request or a direction-clear envelope for its
// requested target. An unreadable request never fails the refusal: its target is simply omitted.
func logicalSwitchRefusalTargetFrom(raw json.RawMessage) *logicalSwitchRefusalTarget {
	if len(raw) == 0 {
		return nil
	}
	var p logicalSwitchRequest
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil
	}
	var clear logicalhistory.DirectionClearOperation
	if err := json.Unmarshal(raw, &clear); err != nil {
		return nil
	}
	if clear.Clear != nil {
		p = clear.Clear.Target
	}
	if p.Launcher == "" && p.Model == "" && p.Runtime == "" && p.Channel == "" {
		return nil
	}
	return &logicalSwitchRefusalTarget{Launcher: p.Launcher, Model: p.Model, Runtime: p.Runtime, Channel: p.Channel}
}

// logicalSwitchingRefusal refuses a send that could not even be queued because its conversation's switch held it at
// that moment. It stays a busy refusal (409, code busy: the hub keeps the owner's message and sends it once the
// conversation takes messages again), says plainly why, and marks itself retryable: nothing went in, and the same
// message can go again. A switch that never finishes is rolled back within logicalSwitchPrepareLimit. When the
// in-flight switch is known, its operation id, phase, preparation deadline and requested target are added as
// optional read-only fields so a client can render progress and poll the operation; with no switch (c == nil) the
// body is the original minimum, byte for byte.
func logicalSwitchingRefusal(ctx context.Context, c *db.LogicalConversation) error {
	data := map[string]any{
		"delivered": "none",
		"reason":    logicalSwitchingReason,
		"retryable": true,
	}
	if c != nil && c.Switch != nil {
		sw := c.Switch
		if sw.OperationID != "" {
			data["operation_id"] = sw.OperationID
		}
		if sw.Phase != "" {
			data["phase"] = sw.Phase
		}
		if !sw.CreatedAt.IsZero() && (sw.Phase == "preparing" || sw.Phase == "prepared" || sw.Phase == "in_doubt") {
			expiresAt := sw.CreatedAt.Add(logicalSwitchPrepareLimit)
			data["expires_at"] = expiresAt.UTC().Format(time.RFC3339Nano)
			retryAfter := expiresAt.Sub(logicalSwitchRefusalNow()).Milliseconds()
			if retryAfter < 0 {
				retryAfter = 0
			}
			data["retry_after_ms"] = retryAfter
		}
		if target := logicalSwitchRefusalTargetFrom(sw.Request); target != nil {
			data["target"] = target
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		// String and number values cannot fail to marshal; keep the historical minimum body as a safe fallback.
		raw = json.RawMessage(`{"delivered":"none","reason":"` + logicalSwitchingReason + `","retryable":true}`)
	}
	return &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments.switching"),
		Data: raw}
}

// logicalTransportKey is the logicalhistory transport marker, aliased so the root dispatch and the component's
// LogicalCall port share one context-key identity.
type (
	logicalTransportKey  = logicalhistory.LogicalTransportKey
	logicalRetireLaneKey = logicalhistory.LogicalRetireLaneKey
)

var withLogicalTransport = logicalhistory.WithLogicalTransport

// This is the single raw source boundary. Its callers have already resolved and
// fenced public identity; it never re-applies a physical session's model or role.
// It takes no plain context: pc names the basis of the call (an execution lease, a
// switch-protocol step or a read), and is refused without one (physical_ctx.go).
func (s *Service) logicalPhysical(pc PhysicalCtx, machine, method string, params any) (result json.RawMessage, err error) {
	ctx, err := pc.admit(method)
	if err != nil {
		return nil, err
	}
	params = pc.fenceParams(method, params)
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if models.StartScopeMethods[method] || method == DeviceSessionSendOnce || method == "assistant.segment.prepare" || method == "session.modes" || method == "session.switch" {
		var execution struct {
			Launcher string `json:"launcher"`
		}
		if json.Unmarshal(raw, &execution) == nil && execution.Launcher != "" {
			if err := s.models().LauncherScopeErr(ctx, machine, execution.Launcher); err != nil {
				return nil, err
			}
		}
	}
	ctx = context.WithValue(ctx, logicalSourceKey{}, true)
	if err := s.checkRoutedWake(ctx, method); err != nil {
		return nil, err
	}
	ctx, unfence, err := roundbind.FenceSend(ctx)
	if err != nil {
		return nil, err
	}
	defer unfence()
	if logicalSendMethod(method) || method == "assistant.segment.prepare" {
		defer func() { err = callerror.WithStartupDelivery(err) }()
	}
	defer larkxComponent(s).Starting(machine, method)(&result, &err) // a segment's: under way until it answers (larkxdm/visitor_starts.go)
	if d := s.logicalHistory().PhysicalDevices(); d != nil {
		if original, ok := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); ok {
			original.MachineID, original.Method, original.Params = machine, method, raw
			request, _ := json.Marshal(original)
			wireMethod := devicewire.MethodCall
			if ctx.Value(logicalRetireLaneKey{}) != nil && nodeproto.SupportsRetireCancel(method) {
				wireMethod = devicewire.MethodRetireCall
			}
			out, handled, err := d.Request(ctx, wireMethod, request)
			if handled {
				if err != nil {
					return nil, err
				}
				return json.Marshal(out)
			}
		}
		return d.CallNode(ctx, machine, method, raw)
	}
	return s.hub.DeviceCall(ctx, DeviceCall{Device: machine, Method: method, Params: raw})
}

func logicalSendMethod(method string) bool {
	return method == DeviceAssistantSend || method == DeviceSessionSend || method == DeviceSessionSendOnce
}

func (s *Service) logicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	if ctx.Value(logicalSourceKey{}) != nil || ctx.Value(historySourceKey{}) != nil {
		return nil, false, nil
	}
	if method == DeviceSessionGet || method == DeviceSessionFollow || method == DeviceSessionUnfollow {
		// Session lookup and fleet follow/unfollow are manager-side fleet methods
		// (logicalDevices.Session and logicalDevices.Follow translate the public root
		// to its active segment and call session.watch/session.unwatch on the node):
		// nodes implement neither session.get nor session.follow/session.unfollow.
		return nil, false, nil
	}
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return nil, false, nil
	}
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil {
		return nil, false, nil
	}
	id, _ := p["session_id"].(string)
	if id == "" {
		return nil, false, nil
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, id)
	if err != nil {
		return nil, true, err
	}
	if c == nil {
		return nil, false, nil
	}
	if c.Deleted {
		return nil, true, db.ErrConversationDeleted
	}
	if c.MachineID != machine || c.SessionID != id {
		return nil, true, logicalRefusal(ctx, "private_segment")
	}
	// The hub owns the public send-once ledger and clarification proofs. Keep
	// those checks on the logical root; its normalized session.send (or guarded
	// answer-again) comes back through this boundary before physical dispatch.
	if method == DeviceSessionSendOnce || method == assistantwire.DeviceAssistantAnswerAgain && p["once_id"] == nil {
		if _, external := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); !external {
			return nil, false, nil
		}
		return nil, true, logicalRefusal(ctx, "message_id_required")
	}
	if method == assistantwire.DeviceAssistantResumeTurn && turnresume.DispatchFrom(ctx) == nil {
		return nil, true, logicalRefusal(ctx, "unavailable")
	}
	navigation := method == proto.MethodSessionInputPreviews || method == proto.MethodSessionItemsWindow
	if method == DeviceSessionItems || method == "session.item" || method == "session.image" || method == DeviceAssistantHandoff || navigation {
		var out json.RawMessage
		for attempt := 0; attempt < 3; attempt++ {
			out, err = s.logicalHistory().Call(ctx, st, c, method, raw)
			if !errors.Is(err, db.ErrConversationHistoryChanged) {
				break
			}
			if navigation {
				return nil, true, &rpc.Error{Code: proto.CodeNavigationChanged, Message: i18n.T(i18n.From(ctx), "chat-navigation.history_changed")}
			}
			if attempt == 2 {
				break
			}
			c, err = st.LogicalConversation(ctx, machine, id)
			if err != nil {
				break
			}
			if c == nil || c.Deleted {
				return nil, true, db.ErrConversationDeleted
			}
		}
		return out, true, err
	}
	active, ok := c.Active()
	if !ok {
		return nil, true, logicalRefusal(ctx, "unavailable")
	}
	if logicalSendMethod(method) && c.Switch == nil && s.logicalHistory().IsVanishedZeroTurnSegment(ctx, c, active) {
		client, _ := p["client_msg_id"].(string)
		if client == "" {
			client, _ = p["once_id"].(string)
		}
		if _, external := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); !external || client != "" {
			recovered, err := s.beginZeroTurnRecoverySwitch(ctx, st, c, active)
			if err != nil {
				return nil, true, err
			}
			c = recovered
			active, ok = c.Active()
			if !ok {
				return nil, true, logicalRefusal(ctx, "unavailable")
			}
		}
	}
	if method == "session.watch" || method == "session.unwatch" {
		s.logicalHistory().SetSessionWatch(machine, id, raw, method == "session.watch")
	}
	var out json.RawMessage
	// Every execution takes a short durable lease (#18578) instead of the FOR SHARE transaction it used to hold
	// across the node call: acquire (one short transaction) -> deliver with no transaction open -> release.
	kind, drained := db.LeaseControl, false
	if logicalSendMethod(method) || method == assistantwire.DeviceAssistantResumeTurn {
		kind = db.LeaseSend
	}
	var a2aMachine string
	if a2aDeliveryMethod(method) {
		a2aMachine = active.MachineID
		if !s.a2aMachineAllowed(ctx, s.a2aConfig(ctx), a2aMachine) {
			return nil, true, logicalRefusal(ctx, "unavailable")
		}
		// Bound concurrent background deliveries per manager. This no longer guards the pool (a lease holds no
		// connection); it keeps one busy peer from queueing unbounded node calls.
		select {
		case s.a2aLogicalWrites <- struct{}{}:
			defer func() { <-s.a2aLogicalWrites }()
		default:
			return nil, true, logicalRefusal(ctx, "busy")
		}
		kind, drained = db.LeaseA2A, true
	}
	// The queue may outlive these permissions and dispatch to another physical segment. Its
	// durable payload and receipt always use the ordinary text prepared by the manager.
	diagnostic, _ := ctx.Value(agyRelayContextKey{}).(agyRelayContext)
	withDiagnostic := diagnostic.matches(machine, method, p)
	if withDiagnostic {
		p["text"] = diagnostic.plain
	}
	ownerMsg, _ := p["client_msg_id"].(string) // before a relay's once_id acquires a synthetic queue id
	dispatched := false
	deliver := func(lease *logicalhistory.HeldLease, current *db.LogicalConversation) error {
		ctx := lease.LeaseCtx()
		active, ok = current.Active()
		if !ok {
			return logicalRefusal(ctx, "unavailable")
		}
		if a2aMachine != "" && active.MachineID != a2aMachine {
			return logicalRefusal(ctx, "busy")
		}
		if method == "session.interrupt" {
			if err := turnresume.RecordStop(ctx, s.turnResumeHost(), machine, id); err != nil {
				return err
			}
		}
		if logicalhistory.ClearIntent(current.Switch) != nil && method == "session.interrupt" {
			return logicalSwitchingRefusal(ctx, current)
		}
		if current.Switch != nil && (method == "session.modes" || method == "session.switch" || method == "session.resume" || method == DeviceAssistantWarm) {
			return logicalRefusal(ctx, "busy")
		}
		if method == assistantwire.DeviceSessionRewind {
			if current.Switch != nil && current.Switch.Phase != "active" {
				return &rpc.Error{Code: "rewind_busy", Message: "Wait for the conversation switch to finish before rewinding."}
			}
			if queue, queued := s.store().(logicalhistory.LogicalSwitchStore); queued {
				if pending, err := queue.ConversationInputPending(ctx, machine, id); err != nil {
					return err
				} else if pending {
					return &rpc.Error{Code: "rewind_busy", Message: "Wait for queued messages before rewinding."}
				}
			}
		}
		var activeCarry *notesCarry
		if method == assistantwire.DeviceAssistantAnswerAgain || logicalSendMethod(method) {
			if c, _ := ctx.Value(notesCarryKey{}).(*notesCarry); c != nil {
				activeCarry = c
			} else if found := s.notesInFlightCarry(ctx, id, notesCarryMsg(p)); found != nil {
				activeCarry = found
				ctx = context.WithValue(ctx, notesCarryKey{}, found)
			}
		}
		if method == assistantwire.DeviceAssistantAnswerAgain || method == assistantwire.DeviceAssistantResumeTurn {
			if current.Switch != nil && (method != assistantwire.DeviceAssistantResumeTurn || current.Switch.Phase != "active") {
				return logicalRefusal(ctx, "busy")
			}
			if err := s.putSupervisionInstructions(ctx, machine, id, p); err != nil {
				return err
			}
		}
		if logicalSendMethod(method) {
			if err := s.putSupervisionInstructions(ctx, machine, id, p); err != nil {
				return err
			}
			// Queues are used throughout a switch, including its first target turn.
			pending := false
			queue, queued := s.store().(logicalhistory.LogicalSwitchStore)
			if queued {
				var err error
				pending, err = queue.ConversationInputPending(ctx, machine, id)
				if err != nil {
					return err
				}
			}
			client, _ := p["client_msg_id"].(string)
			if client == "" {
				client, _ = p["once_id"].(string)
				if client != "" {
					client = proto.SegmentOnceIDPrefix + client
					p["client_msg_id"] = client
				}
			}
			needsQueue := current.Switch != nil || pending
			if _, external := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); !needsQueue && queued && current.Epoch > 1 && (client != "" || !external) {
				// The handoff an idle acceptance kept goes with this input (#14488): the queue attaches it once. A node's
				// own send without a message id cannot be queued, and goes on without it as before.
				handoff, err := queue.ConversationPendingHandoff(ctx, machine, id, active.ID)
				if err != nil {
					return err
				}
				needsQueue = len(handoff) > 0
			}
			if client == "" && needsQueue {
				if _, external := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); external {
					return logicalRefusal(ctx, "message_id_required")
				}
				client = "segment-input:" + randomHex(16)
				p["client_msg_id"] = client
			}
			if client != "" {
				body, e := marshalLogicalInput(ctx, method, p)
				if e != nil {
					return e
				}
				seen, e := st.ConversationInputReceipt(ctx, machine, id, client, body)
				if e = logicalhistory.InputReceiptError(seen, e); e != nil {
					return e
				}
				if seen != "" || needsQueue {
					if seen == "" {
						payload, e := marshalQueuedInput(ctx, method, logicalhistory.QueuedInputParams(p), false)
						if e != nil {
							return e
						}
						if e = st.EnqueueConversationInput(db.WithConversationInputIdentity(ctx, body), machine, id, client, current.Epoch, payload); e != nil {
							return logicalhistory.InputReceiptError("", e)
						}
					}
					s.notesSendOutcome(ctx, activeCarry, false)
					reply := logicalhistory.LogicalQueuedReply{OK: true, Queued: seen != "accepted" && seen != "rejected", Duplicate: seen != "", SessionID: wireids.SessionID(id), ClientMsgID: wireids.ClientMsgID(client)}
					if reply.Queued {
						reply.QueuedDurable = true // EnqueueConversationInput succeeded or the store found the pending receipt.
						// Not gone in yet: the sender sees its bubble with why at once (logical_undelivered.go), and so does
						// every other device from the next snapshot. Never a bare success that then vanishes.
						kept := s.logicalHistory().LogicalQueuedMessage(ctx, machine, id, client)
						reply.Delivered, reply.Undelivered = logicalhistory.LogicalDeliveredLater, &kept
						s.publishSoon()
					}
					out, e = json.Marshal(reply)
					s.historyWake()
					return e
				}
			}
		}
		if logicalSendMethod(method) && logicalSourceMayBeRetired(current) {
			if _, err := s.logicalPhysical(leasedPhysical(lease), active.MachineID, "assistant.segment.restore", map[string]any{"session_id": active.SessionID}); err != nil {
				return err
			}
		}
		if launcher, _ := p["launcher"].(string); launcher != "" && launcher != active.Launcher && (logicalSendMethod(method) || method == "session.modes" || method == "session.switch") {
			target, err := s.logicalTarget(ctx, active.MachineID, launcher)
			if err != nil {
				return err
			}
			route := current.Route(active.ID)
			if target.Engine != active.Engine || s.models().LeavesPrivateProfile(ctx, models.ModelPick{Launcher: active.Launcher, Runtime: route.Runtime, Channel: route.Channel}, models.ModelPick{Launcher: launcher}) {
				return logicalRefusal(ctx, "explicit_switch_required")
			}
		}
		physical := cloneLogicalParams(p, active)
		if withDiagnostic && active.MachineID == machine && active.SessionID == id {
			// This delivery neither queues nor changes the verified recipient, under the same execution lease.
			physical["text"] = diagnostic.block + diagnostic.plain
		}
		for _, key := range []string{"at_item_id", "answer_again_after"} {
			if ref, _ := physical[key].(string); ref != "" {
				source, err := logicalhistory.ActiveItemID(active, ref)
				if err != nil {
					return logicalRefusal(ctx, "private_segment")
				}
				physical[key] = source
			}
		}
		if method == assistantwire.DeviceSessionRewind {
			if ref, _ := physical["target_item_id"].(string); ref != "" {
				source, err := logicalhistory.ActiveItemID(active, ref)
				if err != nil {
					return &rpc.Error{Code: proto.CodeRewindRetiredSegment, Message: "Messages from before switching engines or computers cannot be rewound."}
				}
				physical["target_item_id"] = source
			}
			if exp, _ := physical["expected_history"].(string); exp != "" {
				if current.History != "" && exp != current.History {
					return &rpc.Error{Code: "rewind_mismatch", Message: "The conversation changed before rewinding. Reload and try again."}
				}
				if active.SourceHistory != "" {
					physical["expected_history"] = active.SourceHistory
				} else {
					delete(physical, "expected_history")
				}
			}
		}
		if method == "session.watch" {
			for _, key := range []string{"since_seq", "after_seq"} {
				if n, ok := physical[key].(float64); ok {
					physical[key] = max(0, int(n)-active.Offset)
				}
			}
			physical["history"] = active.SourceHistory
		}
		if err := s.checkRoutedWake(ctx, method); err != nil {
			return err
		}
		var directPolicyStore logicalhistory.LogicalSwitchStore
		if active.Ordinal > 1 && (logicalSendMethod(method) || method == assistantwire.DeviceAssistantAnswerAgain) {
			marker, ok := s.store().(logicalhistory.LogicalSegmentInputStore)
			if !ok {
				return logicalRefusal(ctx, "unavailable")
			}
			s.putSegmentProcessPolicies(ctx, current, physical, false)
			// A node send without a message ID bypasses the queue. Its first dispatch still uses the prepared policy.
			client, _ := physical["client_msg_id"].(string)
			if switches, ok := st.(logicalhistory.LogicalSwitchStore); ok && client == "" && logicalSendMethod(method) && s.supervisionRoleOf(ctx, id).IsLeader() {
				applied, err := s.applyPreparedPolicyToDirectInput(ctx, switches, current, active.ID, physical)
				if err != nil {
					return err
				}
				if applied {
					s.notesSendOutcome(ctx, activeCarry, false)
					directPolicyStore = switches
				}
			}
			if err := marker.MarkConversationSegmentDispatched(ctx, machine, id, active.ID); err != nil {
				return err
			}
		}
		var e error
		if method == assistantwire.DeviceAssistantResumeTurn {
			if !turnresume.DispatchValid(ctx, st, turnresume.DispatchFrom(ctx), active.ID, current.Epoch) {
				return logicalRefusal(ctx, "conversation_changed")
			}
		}
		dispatched = true
		out, e = s.logicalPhysical(leasedPhysical(lease), active.MachineID, method, physical)
		if e == nil && directPolicyStore != nil {
			settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := directPolicyStore.ClearConversationPreparedSupervision(settle, machine, id, active.ID)
			cancel()
			if err != nil {
				s.logf("logical input %s: settle prepared supervision policy: %v", short(id), err)
			}
		}
		if e == nil && method == "session.modes" {
			if modes, ok := s.store().(logicalhistory.LogicalModesStore); ok {
				value := func(key string) *string {
					if v, ok := p[key].(string); ok {
						copy := v
						return &copy
					}
					return nil
				}
				reqModel, reqEffort := s.models().ResolveSegmentModeUpdate(ctx, active.MachineID, active.Launcher, active.Engine, active.Model, value("model"), value("effort"))
				e = modes.SetConversationSegmentModes(ctx, machine, id, current.Epoch, active.ID, reqModel, reqEffort, value("permission_mode"))
				s.logicalHistory().LogicalChanged()
			}
		}
		return e
	}
	withEpoch := func(epoch int64) error {
		lease, current, err := s.logicalHistory().AcquireLogicalLease(ctx, st, machine, id, epoch, kind, method, "", drained)
		if err != nil {
			return err
		}
		defer lease.Release()
		return deliver(lease, current)
	}
	epoch := c.Epoch
	err = withEpoch(epoch)
	if logicalSendMethod(method) && !dispatched && errors.Is(err, db.ErrConversationEpoch) {
		// A switch activated between the read above and the lock: the message is not refused for that. It goes once more
		// at the conversation's new epoch, where the queue or the new segment takes it (the 409s a switch used to cause).
		if next, rerr := st.LogicalConversation(ctx, machine, id); rerr == nil && next != nil && !next.Deleted && next.Epoch != epoch {
			c, epoch = next, next.Epoch
			err = withEpoch(epoch)
		}
	}
	if errors.Is(err, db.ErrConversationEpoch) || errors.Is(err, db.ErrConversationSwitchBusy) {
		if logicalSendMethod(method) || a2aDeliveryMethod(method) {
			if c := s.logicalSwitchInFlight(ctx, machine, id); c != nil {
				return nil, true, logicalSwitchingRefusal(ctx, c)
			}
		}
		return nil, true, logicalRefusal(ctx, "busy")
	}
	if err != nil {
		// The send lease is released. A refused owner input starts no turn,
		// so relays waiting for it need an explicit idle check.
		if ownerMsg != "" && dispatched && logicalSendMethod(method) && logicalNotTaken(err) {
			if queue, ok := st.(logicalhistory.LogicalSwitchStore); ok {
				s.logicalHistory().LogicalInputFailed(ctx, queue, machine, id, ownerMsg)
			}
		}
		if a2aMachine != "" && !dispatched {
			return nil, true, logicalRefusal(ctx, "busy")
		}
		return nil, true, err
	}
	if method == "session.fork" || method == DeviceAssistantAside {
		// The response identifies the newly created branch (or side chat), not its source.
		return out, true, nil
	}
	if method == proto.MethodSessionSwarm {
		return swarmboard.RewriteLogicalBoard(out, c.MachineID, c.SessionID, active.MachineID, active.SessionID), true, nil
	}
	// Control replies may contain the physical session row. Only the public root
	// is returned to the application; source references stay inside the manager.
	return publicLogicalReply(out, c), true, nil
}

func (s *Service) applyPreparedPolicyToDirectInput(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation, segment string, params map[string]any) (bool, error) {
	raw, err := conversationInputHandoff(ctx, st, c, segment)
	if err != nil || len(raw) == 0 {
		return false, err
	}
	var h segmentHandoff
	if err := json.Unmarshal(raw, &h); err != nil {
		return false, err
	}
	return h.applyPreparedLeadPolicy(params, s.supervisionRoleOf(ctx, c.SessionID).IsLeader()), nil
}

// Automatic role context is resolved again at delivery and must not change a
// client's idempotency identity or leave another copy in the durable queue.
func marshalLogicalInput(ctx context.Context, method string, p map[string]any) (json.RawMessage, error) {
	return marshalQueuedInput(ctx, method, logicalhistory.CanonicalizeLogicalInputParams(p), true)
}

func marshalQueuedInput(ctx context.Context, method string, params map[string]any, forReceipt bool) (json.RawMessage, error) {
	queued := logicalInput{Method: method, Params: params}
	if wake, ok := ctx.Value(routedWakeKey{}).(routedWake); ok {
		queued.Wake = &wake
	}
	queued.Transport = logicalhistory.InputTransport(ctx, forReceipt)
	return json.Marshal(queued)
}

func cloneLogicalParams(p map[string]any, active logwire.Segment) map[string]any {
	out := make(map[string]any, len(p))
	for k, v := range p {
		out[k] = v
	}
	out["session_id"] = active.SessionID
	return out
}

func publicLogicalReply(raw json.RawMessage, c *db.LogicalConversation) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	if _, ok := obj["session_id"]; ok {
		obj["session_id"], _ = json.Marshal(c.SessionID)
	}
	if _, ok := obj["machine_id"]; ok {
		obj["machine_id"], _ = json.Marshal(c.MachineID)
	}
	if row, ok := obj["session"]; ok {
		obj["session"] = publicLogicalReply(row, c)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

// Called only after the node/hub authenticated the actual physical caller.
// An alias is never itself evidence that a retired process holds today's role.
func (s *Service) logicalCaller(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error) {
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return machine, session, nil, nil
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, session)
	if err != nil || c == nil {
		return machine, session, c, err
	}
	a, ok := c.Active()
	if c.Deleted || !ok || !s.physicalSameMachine(a.MachineID, machine) || a.SessionID != session {
		return "", "", c, logicalRefusal(ctx, "retired")
	}
	return c.MachineID, c.SessionID, c, nil
}

func logicalNotTaken(err error) bool {
	if err == nil || relayInDoubt(err) {
		return false
	}
	switch nodeDelivered(callerror.WithStartupDelivery(err)) {
	case "none":
		return true
	case "unknown", "yes":
		return false
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return true
	}
	// Older peers also signal some pre-dispatch refusals by code alone.
	code, _ := relayErrCode(err)
	return code == proto.CodeNotFound || code == CodeMachineOffline || code == devicewire.CodeNodeReconnecting ||
		slices.Contains(relaySetupCodes, code)
}

// A switched conversation has an explicit execution choice. Global new-chat
// defaults cannot silently select its retired engine on the next internal send.
func (s *Service) logicalSendModel(ctx context.Context, machine, session string, p map[string]any) (bool, error) {
	return s.resolveLogicalSendModel(ctx, machine, session, p, i18n.From(ctx), false, false)
}

func (s *Service) resolveLogicalSendModel(ctx context.Context, machine, session string, p map[string]any, lang i18n.Lang, supervisor, followsSetting bool) (bool, error) {
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return false, nil
	}
	c, err := st.LogicalConversation(ctx, machine, session)
	if err != nil {
		s.logf("load logical conversation model (%s/%s): %v", machine, short(session), err)
		return true, i18n.Err("assistant-model_pick.err_unreadable")
	}
	if c == nil || c.Epoch == 1 {
		return false, nil
	}
	a, ok := c.Active()
	if !ok || c.Deleted {
		return true, logicalRefusal(ctx, "unavailable")
	}
	if a.Ordinal == 1 {
		return false, nil
	}
	inherited, _ := p[larkAgentInheritedModelKey].(bool)
	askedLauncher, _ := p["launcher"].(string)
	askedModel, _ := p["model"].(string)
	askedModel = strings.TrimSpace(askedModel)
	if askedLauncher == "" && askedModel == "" && !inherited {
		hasLeadPin := false
		if supervisor {
			if _, hasLeadPin = s.models().DirectionModelPin(ctx, session); hasLeadPin {
				if pin, ok := s.logicalLeadPinPick(ctx, machine, session, a.MachineID, a.Launcher, a.Engine, a.Model); ok {
					return true, s.sendOnLogicalPin(ctx, machine, session, p, a, pin, lang)
				}
			}
		}
		if followsSetting && !hasLeadPin && (strings.TrimSpace(a.Model) == "" || s.models().FollowsDefaults(ctx, machine, session)) {
			_ = s.followHandoff(ctx, machine, session, p)
		}
	}
	launcher := askedLauncher
	if launcher != "" {
		target, err := s.logicalTarget(ctx, a.MachineID, launcher)
		if err != nil {
			return true, err
		}
		route := c.Route(a.ID)
		if target.Engine != a.Engine || s.models().LeavesPrivateProfile(ctx, models.ModelPick{Launcher: a.Launcher, Runtime: route.Runtime, Channel: route.Channel}, models.ModelPick{Launcher: launcher}) {
			return true, logicalRefusal(ctx, "explicit_switch_required") // another engine, or out of the segment's managed profile
		}
	} else {
		launcher = a.Launcher
		p["launcher"] = launcher
	}
	if launcher == "" {
		return true, logicalRefusal(ctx, "unknown_engine")
	}
	if askedModel == "" {
		if a.Model != "" {
			p["model"] = a.Model
		} else if !inherited && !proto.IsExternalLauncher(launcher) {
			if effort, _ := p["effort"].(string); effort == "" && a.Effort != "" {
				p["effort"] = a.Effort
			}
			if mode, _ := p["permission_mode"].(string); mode == "" && a.PermissionMode != "" {
				p["permission_mode"] = a.PermissionMode
			}
			delete(p, "model")
			purpose := s.conversationModelPurpose(ctx, machine, session)
			if err := models.PreservePermissionMode(p, func() error { return s.models().ApplyModel(ctx, purpose, p) }); err != nil {
				return true, err
			}
			if !inherited && askedLauncher != "" {
				s.models().KeepSendPick(ctx, machine, session, askedLauncher, true, false, p)
			}
			return true, nil
		} else {
			p["model"] = a.Model
		}
	} else if err := models.CheckModelID(askedModel); err != nil {
		return true, err
	} else {
		p["model"] = askedModel
	}
	if effort, _ := p["effort"].(string); effort == "" && (askedLauncher == "" && askedModel == "" || launcher == a.Launcher && askedModel == a.Model) {
		p["effort"] = a.Effort
	}
	if mode, _ := p["permission_mode"].(string); mode == "" {
		p["permission_mode"] = a.PermissionMode
	}
	if err := s.finishLogicalSendModel(ctx, p, a, c.Route(a.ID)); err != nil {
		return true, err
	}
	if err := s.models().FinishLogicalSendPick(ctx, machine, session, a.MachineID, launcher, askedLauncher, askedModel, inherited, p); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Service) sendOnLogicalPin(ctx context.Context, machine, sid string, p map[string]any, a logwire.Segment, pin models.ModelPick, lang i18n.Lang) error {
	if err := s.models().ModelPickRefusal(ctx, pin.MachineID, pin.Launcher, lang, true); err != nil {
		return err
	}
	if mode, _ := p["permission_mode"].(string); mode == "" {
		p["permission_mode"] = a.PermissionMode
	}
	return models.PreservePermissionMode(p, func() error {
		return s.models().ApplyAndCheckPickFor(ctx, pin.MachineID, s.conversationModelPurpose(ctx, machine, sid), p, pin)
	})
}

// finishLogicalSendModel checks and fingerprints the active segment's choice like a pick on a conversation that never
// switched (applyPickFor). Without model_fingerprint a node keeps the effort it last recorded instead of the one sent
// (UseEffort), so an effort or model changed after a cross-engine switch (epoch >= 2) was saved but did not run, and a
// runtime and channel spec was never projected onto its channel's wire model. A binding already fingerprinted by its
// caller (a Lark /agent purpose) is left as it is.
func (s *Service) finishLogicalSendModel(ctx context.Context, p map[string]any, a logwire.Segment, route db.SegmentRoute) error {
	if fp, _ := p["model_fingerprint"].(string); fp != "" {
		return nil
	}
	launcher, _ := p["launcher"].(string)
	if model, _ := p["model"].(string); launcher == a.Launcher && strings.TrimSpace(model) == a.Model && !proto.IsExternalLauncher(launcher) {
		// The segment's own spec, projected as its preparation and queue project it (logical_switch.go).
		effort, _ := p["effort"].(string)
		s.withSwitchExec(ctx, p, logicalSwitchRequest{Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: effort})
	}
	return s.fingerprintSegmentTurn(ctx, p)
}

// fingerprintSegmentTurn finishes params for a segment's process the way a pick's are (finishModel): the model and
// effort as checked, and model_fingerprint / proc_fingerprint. The preparation, the queue and a direct send all go
// through it, so the process a switch prepared is the one its first input runs in (no restart), and a model or effort
// changed later reaches the node as the choice it runs (UseEffort) rather than being ignored. An external launcher only
// runs inside its own scope and is left as it is.
func (s *Service) fingerprintSegmentTurn(ctx context.Context, params map[string]any) error {
	launcher, _ := params["launcher"].(string)
	if launcher == "" || proto.IsExternalLauncher(launcher) {
		return nil
	}
	model, had := params["model"].(string)
	if strings.TrimSpace(model) == "" {
		delete(params, "model")
	}
	err := models.PreservePermissionMode(params, func() error { return s.models().ApplyPickedModel(ctx, params) })
	if _, set := params["model"]; had && !set {
		params["model"] = "" // the launcher's own default, sent as before
	}
	return err
}
