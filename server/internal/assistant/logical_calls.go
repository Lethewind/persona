package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/larkagentmodel"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
	"net/http"
	"strings"
	"time"
)

type logicalRefusalError struct {
	code string
	rpc  *rpc.Error
}

// larkAgentInheritedModelKey marks a send's params whose model the Lark /agent purpose's binding set (start.go and
// logical_calls.go read it).
const larkAgentInheritedModelKey = larkagentmodel.InheritedModelKey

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
const logicalSwitchingReason = convswitch.SwitchingReason

// logicalSwitchInFlight loads the logical conversation once and returns it while its switch has not activated yet.
// It returns nil when the store holds no logical conversation, the row is missing or deleted, it has no switch, or
// its switch is already active.
func (s *Service) logicalSwitchInFlight(ctx context.Context, machine, id string) *db.LogicalConversation {
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return nil
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, id)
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

// logicalSwitchingRefusal delegates the exact busy-refusal body to convswitch. The root supplies its production
// clock, preparation bound, and direction-clear envelope decoder without making convswitch import logicalhistory.
func logicalSwitchingRefusal(ctx context.Context, c *db.LogicalConversation) error {
	opts := convswitch.NewSwitchingRefusalOptions(logicalSwitchRefusalNow(), logicalhistory.SwitchPrepareLimit,
		func(raw json.RawMessage) (*convswitch.LogicalSwitchRequest, error) {
			var clear logicalhistory.DirectionClearOperation
			if err := json.Unmarshal(raw, &clear); err != nil || clear.Clear == nil {
				return nil, err
			}
			return &clear.Clear.Target, nil
		})
	return convswitch.SwitchingRefusal(ctx, c, opts)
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
	ctx, params = memoryapp.DeferDispatchOrResolve(ctx, params, devicewire.DefersNodeParams(s.logicalHistory().PhysicalDevices(), s.hub))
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
	pc.noteDispatched()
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
		// (logicalhistory.LogicalDevices.Session and logicalhistory.LogicalDevices.Follow translate the public root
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
		return nil, true, rpc.NotSent(err)
	}
	if c == nil {
		return nil, false, nil
	}
	if c.Deleted {
		return nil, true, rpc.NotSent(db.ErrConversationDeleted)
	}
	machine = s.logicalHistory().RootMachine(c, machine, id)
	if c.MachineID != machine || c.SessionID != id {
		return nil, true, logicalRefusal(ctx, "private_segment")
	}
	// The hub owns the public send-once ledger and clarification proofs. Keep
	// those checks on the logical root; its normalized session.send (or guarded
	// answer-again) comes back through this boundary before physical dispatch.
	if method == DeviceSessionSendOnce || method == assistantwire.DeviceAssistantAnswerAgain && p["once_id"] == nil {
		if _, external := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); !external {
			if dispatch := turnresume.DispatchFrom(ctx); dispatch != nil {
				if active, ok := c.Active(); !ok || !turnresume.DispatchValid(ctx, st, dispatch, active.ID, c.Epoch) {
					return nil, true, logicalRefusal(ctx, "conversation_changed")
				}
			}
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
	if epoch, auto := maincompact.SegmentEpoch(ctx); method == DeviceAssistantCompact && auto &&
		(epoch != c.Epoch || s.logicalHistory().IsZeroTurnPreparedSegment(ctx, c, active)) {
		return nil, true, logicalRefusal(ctx, "conversation_changed")
	}
	var dispatched, sideEffect bool
	if logicalSendMethod(method) && c.Switch == nil && s.logicalHistory().IsVanishedZeroTurnSegment(ctx, c, active) {
		client, _ := p["client_msg_id"].(string)
		if client == "" {
			client, _ = p["once_id"].(string)
		}
		if _, external := ctx.Value(logicalTransportKey{}).(devicewire.NodeCall); !external || client != "" {
			recovered, err := s.logicalHistory().BeginZeroTurnRecoverySwitch(ctx, st, c, active, &sideEffect)
			if err != nil {
				return nil, true, managerhost.FinishLogicalError(err, dispatched, sideEffect)
			}
			c = recovered
			active, ok = c.Active()
			if !ok {
				return nil, true, managerhost.RecoveryUnavailable(sideEffect, logicalRefusal(ctx, "unavailable"))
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
	deliver := func(lease *logicalhistory.HeldLease, current *db.LogicalConversation) error {
		ctx := lease.LeaseCtx()
		active, ok = current.Active()
		if !ok {
			return logicalRefusal(ctx, "unavailable")
		}
		if a2aMachine != "" && active.MachineID != a2aMachine {
			return logicalRefusal(ctx, "busy")
		}
		if method == "session.interrupt" || method == assistantwire.DeviceSessionRewind && p["stop"] == true {
			sideEffect = true
			if err := turnresume.RecordStop(ctx, s.turnResumeHost(), machine, id); err != nil {
				return err
			}
		}
		if logicalhistory.ClearIntent(current.Switch) != nil && method == "session.interrupt" {
			return logicalSwitchingRefusal(ctx, current)
		}
		if current.Switch != nil || method == assistantwire.DeviceSessionRewind {
			if err := s.logicalHistory().CheckSwitchControl(ctx, current, method, logicalhistory.RewindOverQueue(p), s.convswitch(), s.logicalHistory().ConversationSwitchBusy); err != nil {
				return err
			}
		}
		var activeCarry *directionowner.NotesCarry
		if method == assistantwire.DeviceAssistantAnswerAgain || logicalSendMethod(method) {
			ctx, activeCarry = s.directions().ResumeNotes(ctx, id, directionowner.NotesMessage(p))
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
						sideEffect = true
						if e = st.EnqueueConversationInput(db.WithConversationInputIdentity(ctx, body), machine, id, client, current.Epoch, payload); e != nil {
							return logicalhistory.InputReceiptError("", e)
						}
					}
					s.directions().SettleNotes(ctx, activeCarry, false)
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
		if logicalSendMethod(method) && logicalhistory.LogicalSourceMayBeRetired(current) {
			if _, err := s.logicalPhysical(leasedPhysical(lease).trackDispatch(&sideEffect), active.MachineID, "assistant.segment.restore", map[string]any{"session_id": active.SessionID}); err != nil {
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
		physical := logicalhistory.CloneLogicalParams(p, active)
		if withDiagnostic && active.MachineID == machine && active.SessionID == id {
			// This delivery neither queues nor changes the verified recipient, under the same execution lease.
			physical["text"] = diagnostic.block + p["text"].(string)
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
		if method == assistantwire.DeviceSessionRewind || method == assistantwire.DeviceSessionRewindPreview {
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
			s.logicalHistory().PutSegmentProcessPolicies(ctx, current, physical, false)
			// A node send without a message ID bypasses the queue. Its first dispatch still uses the prepared policy.
			client, _ := physical["client_msg_id"].(string)
			if switches, ok := st.(logicalhistory.LogicalSwitchStore); ok && client == "" && logicalSendMethod(method) && s.supervisionRoleOf(ctx, id).IsLeader() {
				applied, err := s.applyPreparedPolicyToDirectInput(ctx, switches, current, active.ID, physical)
				if err != nil {
					return err
				}
				if applied {
					s.directions().SettleNotes(ctx, activeCarry, false)
					directPolicyStore = switches
				}
			}
			sideEffect = true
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
		out, e = s.logicalPhysical(leasedPhysical(lease).trackDispatch(&dispatched), active.MachineID, method, physical)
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
	if !sideEffect && (errors.Is(err, db.ErrConversationEpoch) || errors.Is(err, db.ErrConversationSwitchBusy)) {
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
		if a2aMachine != "" && !dispatched && !sideEffect {
			return nil, true, logicalRefusal(ctx, "busy")
		}
		return nil, true, managerhost.FinishLogicalError(err, dispatched, sideEffect)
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
	return s.logicalHistory().PublicRewindPreview(ctx, method, machine, id, active, publicLogicalReply(out, c)), true, nil
}

func (s *Service) applyPreparedPolicyToDirectInput(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation, segment string, params map[string]any) (bool, error) {
	raw, err := convswitch.InputHandoff(ctx, st, c, segment)
	if err != nil || len(raw) == 0 {
		return false, err
	}
	return logicalhistory.ApplyPreparedLeadPolicy(raw, params, s.supervisionRoleOf(ctx, c.SessionID).IsLeader())
}

// Automatic role context is resolved again at delivery and must not change a
// client's idempotency identity or leave another copy in the durable queue.
func marshalLogicalInput(ctx context.Context, method string, p map[string]any) (json.RawMessage, error) {
	return marshalQueuedInput(ctx, method, logicalhistory.CanonicalizeLogicalInputParams(p), true)
}

func marshalQueuedInput(ctx context.Context, method string, params map[string]any, forReceipt bool) (json.RawMessage, error) {
	params, mem := memoryapp.PrepareQueuedDispatch(ctx, params, forReceipt)
	queued := logicalInput{Method: method, Params: params, Memory: mem, Transport: logicalhistory.InputTransport(ctx, forReceipt)}
	if wake, ok := ctx.Value(routedWakeKey{}).(routedWake); ok {
		queued.Wake = &wake
	}
	return json.Marshal(queued)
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

type logicalInput struct {
	Method    string                    `json:"method"`
	Params    map[string]any            `json:"params"`
	Memory    *memoryapp.QueuedDispatch `json:"memory,omitempty"`
	Transport *devicewire.NodeCall      `json:"transport,omitempty"`
	Wake      *routedWake               `json:"card_wake,omitempty"`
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

func logicalNotTaken(err error) bool { return logicalhistory.LogicalNotTaken(err) }

// A switched conversation has an explicit execution choice. Global new-chat
// defaults cannot silently select its retired engine on the next internal send.
func (s *Service) resolveLogicalSendModel(ctx context.Context, machine, session string, p map[string]any, lang i18n.Lang, supervisor, followsSetting bool) (bool, error) {
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return false, nil
	}
	c, err := s.physicalLogicalConversation(ctx, st, machine, session)
	if err != nil {
		s.logf("load logical conversation model (%s/%s): %v", machine, short(session), err)
		return true, i18n.Err("assistant-model_pick.err_unreadable")
	}
	if c == nil {
		return false, nil
	}
	a, ok := c.Active()
	if !ok || c.Deleted {
		return true, logicalRefusal(ctx, "unavailable")
	}
	if a.Ordinal == 1 && a.SessionID == c.SessionID && a.MachineID == c.MachineID {
		return false, nil
	}
	follows := followsSetting && !s.schedule().KeepsFollowupModel(ctx, machine, session, p)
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
		if follows && !hasLeadPin && !models.Relaying(ctx) && (strings.TrimSpace(a.Model) == "" || s.models().FollowsDefaults(ctx, machine, session)) {
			_ = s.followHandoff(ctx, machine, session, p)
		}
	}
	route := c.Route(a.ID)
	launcher := askedLauncher
	if launcher != "" {
		target, err := s.logicalTarget(ctx, a.MachineID, launcher)
		if err != nil {
			return true, err
		}
		if target.Engine != a.Engine || s.models().LeavesPrivateProfile(ctx, models.ModelPick{Launcher: a.Launcher, Runtime: route.Runtime, Channel: route.Channel}, models.ModelPick{Launcher: launcher}) {
			return true, logicalRefusal(ctx, "explicit_switch_required") // another engine, or out of the segment's managed profile
		}
	}
	purpose := s.conversationModelPurpose(ctx, machine, session)
	launcher, done, err := s.models().ApplyLogicalSegmentDefault(ctx, purpose, machine, session, a.MachineID, a.Launcher, a.Engine, route.Runtime, route.Channel, a.Model, a.Effort, a.PermissionMode, askedLauncher, askedModel, inherited, follows, p, s.segmentEngine(ctx, a.MachineID))
	if done {
		return true, err
	}
	if launcher == "" {
		return true, logicalRefusal(ctx, "unknown_engine")
	}
	if askedModel == "" {
		p["model"] = a.Model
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
	if err := s.models().ModelPickRefusal(ctx, pin.MachineID, pin.Launcher, lang, true); err != nil && s.models().PickWaitsForSwitch(machine, sid, p, pin) {
		return nil
	} else if err != nil {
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
		s.logicalHistory().WithSwitchExec(ctx, p, convswitch.LogicalSwitchRequest{Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: effort})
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

// Tool is the assistant's assistant.tool entry point: the component first establishes logical authority, then runs
// the inner executor through Services.Tool.
func (s *Service) Tool(ctx context.Context, call ToolCall) proto.ToolResult {
	return s.logicalHistory().Tool(ctx, call)
}

// NodeRequest, NodeAnswer and NodeEvent are the logical-authority entry points the root's bus and the package's
// white-box tests call; the authority core lives in the component and the raw fleet calls stay on the Service.
func (s *Service) NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return s.logicalHistory().NodeRequest(ctx, machine, method, params)
}

func (s *Service) NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return s.logicalHistory().NodeAnswer(ctx, machine, method, params)
}

func (s *Service) NodeEvent(machine, event string, raw json.RawMessage) bool {
	return s.logicalHistory().NodeEvent(machine, event, raw)
}

// Forwarders for the files that still use logical history's old root names; they are the move's debt, listed in
// logicalhistory.map's header. visibleSegments and physicalHistoryCall serve files of the to-do, task and supervise
// lane (#19908: supervise_owner_result.go, todo_context_snapshot.go) until that lane can name the component, and
// visibleSegments also conversations_switch_fresh_segment_test.go, whose import of the component would add a root
// test line. physicalHistoryCall, logicalHistoryPage and logicalFullItem serve the topics component's adapter
// (kernel/assembly/topics.go), and logicalPageLimit, a one-line copy over histguard's, the root's topics test
// (conversation_topics_test.go), until those files are next edited.
func visibleSegments(c *db.LogicalConversation) []logwire.Segment {
	return logicalhistory.VisibleSegments(c)
}

func (s *Service) physicalHistoryCall(ctx context.Context, machine, method string, p any, out any) error {
	return s.logicalHistory().PhysicalCall(ctx, machine, method, p, out)
}

func (s *Service) logicalHistoryPage(ctx context.Context, st logicalhistory.LogicalConversationStore, c *db.LogicalConversation, p historyParams) (historyPage, error) {
	return s.logicalHistory().Page(ctx, st, c, p)
}

func (s *Service) logicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p historyParams) (json.RawMessage, error) {
	return s.logicalHistory().FullItem(ctx, c, method, p)
}

func logicalPageLimit(p historyParams) int {
	return histguard.LogicalPageLimit(p.Through != nil, p.After != nil, p.Turns, p.Limit)
}

// The node resolves a registered native/runtime execution path. An empty or
// unrecognized path cannot be made valid by guessing from a launcher name.
func (s *Service) logicalTarget(ctx context.Context, machine, launcher string) (devicewire.SegmentTarget, error) {
	return s.checkLogicalTarget(ctx, machine, launcher, "")
}

// segmentEngine says which engine a launcher runs on machine.
func (s *Service) segmentEngine(ctx context.Context, machine string) func(string) (string, error) {
	return func(launcher string) (string, error) {
		target, err := s.logicalTarget(ctx, machine, launcher)
		return target.Engine, models.Asked(ctx, err)
	}
}

// followsDefault is whether conversation session on machine follows its model purpose's default, and that purpose.
func (s *Service) followsDefault(ctx context.Context, machine, session string) (follows bool, purpose string) {
	cfg, purposeMachine := s.settings(ctx), machine
	main := cfg.Main != "" && session == cfg.Main && s.sameConversationMachine(session, cfg.mainRouteMachine(), machine)
	if main {
		purposeMachine = cfg.mainRouteMachine()
	}
	return main || s.supervisionRoleOf(ctx, session).IsLeader() || s.isBackground(ctx, session) || s.isTaskConversation(ctx, machine, session) || s.startedByTask(session) || s.models().FollowsDefaults(ctx, machine, session), s.conversationModelPurpose(ctx, purposeMachine, session)
}

// logicalEngine is the execution identity the node resolves for launcher and whether it prepares a segment.
func (s *Service) logicalEngine(ctx context.Context, machine, launcher string) (string, bool, error) {
	target, err := s.logicalTarget(ctx, machine, launcher)
	if err != nil {
		return "", false, err
	}
	return target.Engine, target.Registered && target.Prepare, nil
}

func (s *Service) checkLogicalTarget(ctx context.Context, machine, launcher, resume string) (devicewire.SegmentTarget, error) {
	var target devicewire.SegmentTarget
	if err := s.models().LauncherScopeErr(ctx, machine, launcher); err != nil {
		return target, err
	}
	params := map[string]any{"launcher": launcher}
	if resume != "" {
		params["resume_session"] = resume
	}
	raw, err := s.logicalPhysical(switchProtocolPhysical(ctx, 0), machine, "assistant.segment.check", params)
	if err != nil {
		return target, err
	}
	if json.Unmarshal(raw, &target) != nil || !logicalhistory.KnownSegmentTarget(target) {
		return target, logicalRefusal(ctx, "unknown_engine")
	}
	return target, nil
}

// sessionEngineAgent is the agent a session row runs; the row-default rule
// lives in proto so the models base and turnresume share one interpretation.
func (s *Service) segmentsEnabled(ctx context.Context) bool {
	return s.convswitch().SegmentsEnabled(ctx)
}

// larkAgentModel is the existing Lark /agent conversation's model follower. It holds no state, so each use makes it,
// also for a Service a test builds as a literal.
func (s *Service) larkAgentModel() *larkagentmodel.Component {
	return assembly.NewLarkAgentModel(s, assembly.LarkAgentModelPorts{
		ConversationSwitchResolver: s.conversationSwitchResolver,
		Convswitch:                 s.convswitch,
		HistoryWake:                s.historyWake,
		LarkAgentConversation:      s.larkAgentConversation,
		LarkxChannelOrigin:         s.larkAgentChannelOrigin,
		LogicalChanged:             func() { s.logicalHistory().LogicalChanged() },
		LogicalEngine:              s.logicalEngine,
		LogicalSendModel: func(ctx context.Context, machine, session string, p map[string]any) (bool, error) {
			return s.resolveLogicalSendModel(ctx, machine, session, p, i18n.From(ctx), false, false)
		},
		Models:             s.models,
		SegmentsEnabled:    s.segmentsEnabled,
		SessionEngineAgent: proto.SessionEngineAgent,
	})
}

// convswitch gets the conversation switch book on first use, including for a Service a test builds as a literal.
func (s *Service) convswitch() *convswitch.Component {
	if c := s.convswitchComponent.Load(); c != nil {
		return c
	}
	s.convswitchComponent.CompareAndSwap(nil, assembly.NewConvSwitch(s, s, s.physicalSameMachine, assembly.ConvSwitchPorts{
		AccessibleConversationOnMachine: func(ctx context.Context, machine, self, id string) (proto.Session, error) {
			return s.accessibleConversationOnMachine(ctx, machine, self, id)
		},
		AutoFresh: func() convswitch.RotationPolicy {
			return s.autoFresh()
		},
		ConversationSwitch: func() convswitch.ConversationSwitch {
			if _, ok := s.store().(logicalhistory.LogicalSwitchStore); !ok {
				return nil
			}
			return s.logicalHistory()
		},
		ConfirmOutbound:           s.outboundGate().Confirm,
		ConversationSwitchBlocked: s.conversationSwitchBlocked,
		DirectionMachine:          s.directionMachineNow,
		HistoryWake:               s.historyWake,
		KnownSpace:                s.knownSpace,
		LimitFallbackStatus: func(ctx context.Context, item convswitch.ConversationSwitchItem, row proto.Session,
			fb convswitch.ConversationSwitchFallback) (valid, held bool) {
			machine, id := item.Machine, item.ConversationID
			valid = s.limitFallbackStillStopped(ctx, machine, id, row, fb) &&
				s.models().CheckLimitFallbackTarget(ctx, item.Target, time.Now()) == nil
			return valid, fb.FailedTurnAt.IsZero() &&
				(s.logicalHistory().ConversationSwitchBusy(machine, id, row) || s.meetingHooks().TurnNow(machine, id))
		},
		LimitRestoreNodeOffline: s.limitRestoreNodeOffline,
		LinkDown: func(err error) bool {
			linkErr := busError(err)
			return errors.Is(linkErr, apierr.ErrOffline) || errors.Is(linkErr, rpc.ErrClosed)
		},
		LogicalChanged: func() { s.logicalHistory().LogicalChanged() },
		MachineID: func(ctx context.Context) string {
			return s.settings(ctx).MachineID
		},
		Models:              func() convswitch.SwitchModels { return s.models() },
		PendingBatchCleared: func(ctx context.Context, id string) { s.resumeSetupRelays(ctx, "", id) },
		Refusal:             logicalRefusal,
	}, s.settleLimitFallbacks, s.settleMachineFallbacks, s.autoFresh().Settle))
	return s.convswitchComponent.Load()
}

func (s *Service) conversationSwitchBlocked(machine, id string, row proto.Session, fresh bool) (blocked, needsYou bool) {
	v := s.logicalHistory().ConversationExecutionView(machine, id, row, fresh)
	return v.SwitchBlocked(), v.NeedsYou()
}

func (s *Service) logicalSwitchRoutes() {
	s.logicalHistory().LogicalDeliveryRoutes()
	s.logicalHistory().DirectionClearRoutes()
	s.handle("GET /api/v1/assistant/conversations/{id}/segments", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := r.Context()
		machine, id := r.URL.Query().Get("machine_id"), r.PathValue("id")
		st, ok := s.store().(logicalhistory.LogicalSwitchStore)
		if machine == "" || !ok {
			apierr.Call(w, logicalRefusal(ctx, "unavailable"))
			return
		}
		c, err := s.physicalLogicalConversation(ctx, st, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		machine = s.logicalHistory().RootMachine(c, machine, id)
		if !s.models().KeepsPickOn(ctx, id, machine) {
			apierr.Call(w, logicalRefusal(ctx, "unavailable"))
			return
		}
		epoch := int64(1)
		var operation any
		if c != nil {
			if c.Deleted || c.MachineID != machine || c.SessionID != id {
				apierr.Call(w, logicalRefusal(ctx, "private_segment"))
				return
			}
			epoch = c.Epoch
			if c.Switch != nil {
				operation = convswitch.ActiveOperationView(c.Switch, s.logicalHistory().IdleSwitchTarget(ctx, c, s.convswitch()))
			}
		}
		role, err := s.logicalHistory().LogicalRoleRequired(ctx, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		physicalMachine := machine
		if c != nil {
			if active, ok := c.Active(); ok {
				physicalMachine = active.MachineID
			}
		}
		enabled := s.segmentsEnabled(ctx)
		view := map[string]any{"enabled": enabled, "reference_carry": enabled, "epoch": epoch, "switch": operation,
			"supervision_required": role, "blocked_input": s.logicalHistory().LogicalBlockedInput(ctx, st, c),
			"direction_clear": enabled && s.logicalHistory().DirectionClearEligible(ctx, id) && s.logicalHistory().SupportsDirectionClear(physicalMachine)}
		if row, known := s.session(ctx, machine, id); known {
			ev := s.logicalHistory().ConversationExecutionViewWith(ctx, machine, id, row, false, s.pendingInteractions(), c != nil && c.Switch != nil)
			view["execution_state"] = ev.State().String()
			if reason := ev.Reason(); reason != "" {
				view["execution_reason"] = reason
			}
		}
		if enabled && c != nil {
			if r.URL.Query().Get("agy_fallback_status") == "1" && s.convswitch().AgyFallbackHandoffPending(ctx, machine, id, epoch) {
				view["agy_fallback_handoff_pending"] = true
			}
			if err := s.autoFresh().AddSessionBoundariesNegotiated(ctx, c, view, r.URL.Query().Get("timeline_meta") == "1"); err != nil {
				apierr.Call(w, err)
				return
			}
		}
		apierr.WriteJSON(w, view)
	})
}

func (s *Service) relayExecutionSnapshot(ctx context.Context, machine, id string, fresh bool) (queued int, known, draining, held, recovering bool, blocker string, compactPending bool) {
	compactPending = fresh && s.autoCompact().HasPendingInteraction(machine, id)
	b := &s.relays
	b.mu.Lock()
	loaded := b.loaded
	if !loaded && (s.store() != nil || b.st.Queue == nil) {
		loaded = s.relayLocked(ctx)
	}
	queued, known, draining, held = b.st.Queue.Waiting(id), loaded || b.st.Queue != nil, b.sending.Sending(id), supervisequeue.QueueYieldsToSwitch(b.holdsLocked(&b.st), id, b.st.Queue.Of(id), b.sentByLocked(id), b.clock(), !fresh && s.convswitch().HasPendingBatch(id))
	b.mu.Unlock()
	recovering, blocker = s.relays.patrol.Load().Status(id)
	return queued, known, draining, held, recovering, blocker, compactPending
}

func (s *Service) logicalExecutionMachine(ctx context.Context, machine, session string) string {
	return convswitch.ExecutionMachine(ctx, s.store(), s.rootMachine(machine, session), session)
}

// The loop is independent of the switch-enable setting: disabling new switches
// must not strand existing routing, queued messages or deferred closures.

func (s *Service) segmentTodos(ctx context.Context, sid, machine, summary string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lang := string(s.lang(ctx))
	receipts := ""
	if s.promiseCheckEligible(ctx, machine, sid) {
		receipts = promisecheck.Recovery(ctx, s.store(), machine, sid, lang)
	}
	if sid == "" || s.ensureTodosLoaded(ctx) != nil {
		return receipts
	}
	hidden := s.privateSeats(ctx, sid)
	if hidden == nil {
		return receipts
	}
	todos := s.todos.segmentTasks(sid, hidden)
	waits := truth.Read(ctx, waitHost{s, todos, machine, sid, nil, hidden, nil})
	waits.AuditSummary(summary, s.logf)
	var ptrs []segmentrotate.OpenTodoPointer
	for _, t := range todos {
		if t.DoneAt != nil || t.CancelledAt != nil {
			continue
		}
		phase := string(t.Phase)
		if phase == "" && t.Supervision != nil {
			phase = t.Supervision.State
		}
		item := truth.NewHandoff(t.ID, t.Title, phase, t.Stage, t.UpdatedAt, t.CreatedAt)
		item.Wait(cmp.Or(t.WaitingOn, t.WaitingKind), "")
		if v := t.Supervision; v != nil && v.Parked != nil {
			item.Wait(v.Parked.WaitingOn, v.Parked.Reason)
		}
		item.Runtime(t.WaitState)
		ptrs = append(ptrs, truth.Pointer(waits, item, segmentrotate.NewOpenTodoPointer))
	}
	return segmentrotate.FormatRecoveryPointers(lang, ptrs, receipts)
}

type historyWire struct{ *Service }

func (w historyWire) CachedFeed(conversation string, ids []proto.FeedID) []assistantwire.FeedItem {

	return w.tasks.memory.History(conversation, ids)

}

func (w historyWire) Canonical(machine string) string { return w.canonical(machine) }

func (w historyWire) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return w.conversationAvailable(ctx, machine, id)
}

func (w historyWire) Handoff(summary string, recent []prompts.HandoffTurn, partial bool) (json.RawMessage, error) {
	return logicalhistory.MarshalBoundedHandoff(summary, recent, partial)
}

func (w historyWire) HiddenFromExtension(ctx context.Context, id string) bool {
	return w.feedHiddenFromExtension(ctx, id)
}

func (w historyWire) HistoryAnswer(ctx context.Context, machine string, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return w.historyCall(ctx, machine, method, raw)
}

func (w historyWire) HistoryRewound(machine, sid string) {

	w.historyChanged(machine, sid)
	w.historyWake()

}

func (w historyWire) Hub() ports.Hub {
	return w.hub
}

func (w historyWire) IsMain(ctx context.Context, machine string, sid string) bool {

	cfg := w.settings(ctx)
	return sid == cfg.Main && (machine == "" || machine == cfg.mainRouteMachine())

}

func (w historyWire) ListedSession(ctx context.Context, machine string, sid string) (proto.Session, bool) {
	return w.historySession(ctx, machine, sid)
}

func (w historyWire) LogicalChanged() {
	w.logicalHistory().LogicalChanged()
}

func (w historyWire) LogicalConversation(ctx context.Context, st ports.LogicalConversationStore, machine string, session string) (*db.LogicalConversation, error) {
	return w.physicalLogicalConversation(ctx, st, machine, session)
}

func (w historyWire) LogicalRewind(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, bool, error) {

	return w.logicalCall(context.WithValue(ctx, logicalTransportKey{}, call), machine, call.Method, call.Params)

}

func (w historyWire) PhysicalDevices() ports.Devices {

	return w.logicalHistory().PhysicalDevices()

}

func (w historyWire) PresentFeed(ctx context.Context, items []assistantwire.FeedItem) {

	for i, item := range items {
		items[i] = w.presentFeedItem(ctx, item, nil)
	}
	w.settleCards(ctx, items)
	w.fileCards(ctx, items)

}

func (w historyWire) RawFeed(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error) {
	return w.rawFeedAll(ctx, conversation, since)
}

func (w historyWire) ReadPhysical(ctx context.Context, machine string, method string, params any) (json.RawMessage, error) {

	return w.logicalPhysical(readOnlyPhysical(ctx), machine, method, params)

}

func (w historyWire) SupersedeQuotes(ctx context.Context, conversation string, truncatedIDs []string) {
	w.supersedeQuotes(ctx, conversation, truncatedIDs)
}

func (w historyWire) Supervises(ctx context.Context, id string) bool { return w.supervises(ctx, id) }

func (w historyWire) UnwrittenSegmentReadable(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {

	return w.logicalHistory().IsUnwrittenSegmentReadable(ctx, c, seg)

}

func (w historyWire) DeviceLayer() ports.Devices {
	return w.devs
}

func (w historyWire) Epoch() string {
	return w.epoch
}

func (w historyWire) PhysicalSameMachine(a, b string) bool { return w.physicalSameMachine(a, b) }

func (w historyWire) PhysicalAliases(machine string) []string { return w.physicalAliases(machine) }

func (w historyWire) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return w.physicalLogicalIndex(index, machine, session)
}

func (w historyWire) LogicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return w.logicalCall(ctx, machine, method, raw)
}

func (w historyWire) LogicalCaller(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error) {
	return w.logicalCaller(ctx, machine, session)
}

func (w historyWire) NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return w.nodeRequest(ctx, machine, method, params)
}

func (w historyWire) NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return w.nodeAnswer(ctx, machine, method, params)
}

func (w historyWire) NodeEvent(machine, event string, params json.RawMessage) bool {
	return w.nodeEvent(machine, event, params)
}

func (w historyWire) Tool(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	return w.tool(ctx, call)
}

func (w historyWire) ModuleRuntime() *modruntime.Runtime {
	return &w.moduleRuntime
}

func (w historyWire) Models() *models.Component { return w.models() }

func (w historyWire) WakeSchedule() {
	w.schedule().WakeSchedule()
}

func (w historyWire) ActiveSupervisor(ctx context.Context, id string) (supervisionstore.Record, bool) {
	return w.activeSupervisor(ctx, id)
}

func (w historyWire) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return w.supervisionRoleOf(ctx, id)
}

func (w historyWire) SupervisionRuntimeRefusal(ctx context.Context, machine string) error {
	return w.supervisionRuntimeRefusal(ctx, machine)
}

func (w historyWire) ElicitationReachable(ix proto.Interaction) bool {
	return w.elicitationReachable(ix)
}

func (w historyWire) SegmentsEnabled(ctx context.Context) bool { return w.segmentsEnabled(ctx) }

func (w historyWire) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return w.guestOf(ctx, machine, session)
}

func (w historyWire) Followed(machine, session string) bool { return w.followed(machine, session) }

func (w historyWire) MachinePhysicallyOffline(ctx context.Context, machine string) bool {
	return w.machinePhysicallyOffline(ctx, machine)
}

func (w historyWire) ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	return w.readNotedSpaces(ctx, ids)
}

func (w historyWire) TrackStrictness(ctx context.Context, space string) int {

	return w.trackPolicy(ctx, space).Strictness()

}

func (w historyWire) DirectionClearFacts(ctx context.Context, id string) (bool, bool, bool) {

	seat, active := w.activeSupervisor(ctx, id)
	d, hasDir, loaded := w.directions().Snapshot(ctx, id)
	return convpins.DirectionClearFacts(active, seat.IsSpace(), !active && w.ordinarySideEligible(ctx, id), hasDir, loaded, d.Outside != nil, d.EndedAt != nil)

}

func (w historyWire) PendingInteractions() []proto.Interaction {
	return w.pendingInteractions()
}

func (w historyWire) IsAssistantRow(row proto.Session) bool {
	return w.isAssistantRow(row)
}

func (w historyWire) SupervisionInstructions(ctx context.Context, machine, id string) (string, error) {
	return w.supervisionInstructions(ctx, machine, id)
}

func (w historyWire) UnlistedSessionMissing(ctx context.Context, machine, session string, matchPrefix bool) bool {

	return w.probeUnlistedSession(ctx, machine, session, matchPrefix) == sessionPresenceMissing

}

func (w historyWire) FleetInteraction(id string) (live proto.Interaction, local bool, graceEnded bool, exists bool) {

	v, ok := w.fleet.cards.View(id)
	return v.Ix(), v.Local(), v.GraceEnded(), ok

}

func (w historyWire) FleetInteractionLive(id string) bool { return w.fleet.cards.Has(id) }

func (w historyWire) ReservedCardError(ix proto.Interaction) error {

	if approvaldurable.ReservedCard(ix) {
		return errReservedCard
	}
	return nil

}

func (w historyWire) RelayReleaseUnstartedTurn(id, clientMsgID string) {

	b := &w.relays
	b.mu.Lock()
	if turn, ok := b.ownerTurns[id]; ok && clientMsgID != "" && turn.clientMsgID == clientMsgID && !turn.working {
		delete(b.ownerTurns, id)
	}
	b.mu.Unlock()

}

func (w historyWire) QueuedFor(id string) int { return w.queuedFor(id) }

func (w historyWire) DrainIfIdle(ctx context.Context, machine, id string) {
	w.drainIfIdle(ctx, machine, id)
}

func (w historyWire) WakeRelaysFor(machine, sid string) { w.wakeRelaysFor(machine, sid) }

func (w historyWire) HistoryWake() { w.historyWake() }

func (w historyWire) HistorySignal(machine, event string, raw json.RawMessage) {
	w.historySignal(machine, event, raw)
}

func (w historyWire) PublishSoon() { w.publishSoon() }

func (w historyWire) AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error) {
	return w.appendFeedItem(ctx, id, once, conversation, kind, ref, body, at)
}

func (w historyWire) SetSessionsFromNode(m string, rows []proto.Session, p logicalhistory.Projection) {
	w.setSessionsFromNode(m, rows, p)
}

func (w historyWire) InOrder(fn func()) {
	w.logicalHistory().InOrder(fn)
}

func (w historyWire) ForgetSearchRefusals() {

	if search := w.search.Load(); search != nil {
		search.ForgetRefusals()
	}

}

func (w historyWire) PhysicalCall(ctx context.Context, basis logicalhistory.PhysicalBasis, epoch int64, lease *logicalhistory.HeldLease, machine, method string, params any) (json.RawMessage, error) {
	return w.logicalHistoryPhysicalCall(ctx, basis, epoch, lease, machine, method, params)
}

func (w historyWire) Now() time.Time {

	if w.logicalInputClock != nil {
		return w.logicalInputClock()
	}
	return time.Now()

}

var (
	_ logicalhistory.Host                   = historyWire{}
	_ logicalhistory.DeviceServices         = historyWire{}
	_ logicalhistory.DeliveryServices       = historyWire{}
	_ logicalhistory.HistoryFeedServices    = historyWire{}
	_ logicalhistory.ModelServices          = historyWire{}
	_ logicalhistory.SupervisionServices    = historyWire{}
	_ logicalhistory.SpaceDirectionServices = historyWire{}
	_ logicalhistory.ScheduleServices       = historyWire{}
	_ logicalhistory.SwitchPlatformServices = historyWire{}
)

func (w historyWire) MissingTranscript(err error) bool {
	return logicalhistory.IsMissingTranscriptErr(err)
}

func (w historyWire) AppendFeedOnce(ctx context.Context, id, conversation, kind, ref string, body any) (bool, error) {
	return w.appendFeedOnce(ctx, id, conversation, kind, ref, body)
}

func (w historyWire) Refusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}
func (w historyWire) PersistentOwnerProposal(ix proto.Interaction) bool {
	return persistentOwnerProposal(ix)
}
func (w historyWire) BusError(err error) error { return busError(err) }
func (w historyWire) RootMachine(machine, session string) string {
	return w.rootMachine(machine, session)
}
func (w historyWire) SameConversationMachine(session, a, b string) bool {
	return w.sameConversationMachine(session, a, b)
}
func (w historyWire) IsConfirmedVisitor(ctx context.Context, machine, id string) bool {
	return w.isConfirmedVisitor(ctx, machine, id)
}
func (w historyWire) RelayExecutionSnapshot(ctx context.Context, machine, id string, fresh bool) (int, bool, bool, bool, bool, string, bool) {
	return w.relayExecutionSnapshot(ctx, machine, id, fresh)
}
func (w historyWire) LogicalTarget(ctx context.Context, machine, launcher, resume string) (devicewire.SegmentTarget, error) {
	return w.checkLogicalTarget(ctx, machine, launcher, resume)
}
func (w historyWire) SegmentEngine(ctx context.Context, machine string) func(string) (string, error) {
	return w.segmentEngine(ctx, machine)
}
func (w historyWire) FollowsDefault(ctx context.Context, machine, session string) (bool, string) {
	return w.followsDefault(ctx, machine, session)
}
func (w historyWire) IsBackground(ctx context.Context, id string) bool {
	return w.isBackground(ctx, id)
}
func (w historyWire) LookupConversationMachine(ctx context.Context, session string) (string, bool, error) {
	return w.lookupConversationMachine(ctx, w.settings(ctx), session, 0)
}
func (w historyWire) DirectionNames(ctx context.Context) (map[string]string, map[string]string) {
	titles, _ := w.titles.Snapshot()
	names := w.directionNames(ctx, w.settings(ctx), titles, true)
	titleNames := make(map[string]string, len(titles))
	for id, title := range titles {
		titleNames[id] = title.Title()
	}
	return names, titleNames
}
func (w historyWire) Directions() logicalhistory.DirectionNotes { return w.directions() }
func (w historyWire) Schedule() logicalhistory.ScheduleFollowup { return w.schedule() }
func (w historyWire) Convswitch() *convswitch.Component         { return w.convswitch() }
func (w historyWire) SegmentTodos(ctx context.Context, sid, machine, summary string) string {
	return w.segmentTodos(ctx, sid, machine, summary)
}
func (w historyWire) CancelMachineFallback(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation) error {
	return w.cancelMachineFallback(ctx, st, c)
}
func (w historyWire) MachineFallbackReady(ctx context.Context, c *db.LogicalConversation, p convswitch.LogicalSwitchRequest) bool {
	return w.machineFallbackReady(ctx, c, p)
}
func (w historyWire) MachineFallbackValid(ctx context.Context, machine, id string, c *db.LogicalConversation, p convswitch.LogicalSwitchRequest) bool {
	return w.machineFallbackValid(ctx, machine, id, c, p)
}
func (w historyWire) CheckRoutedWake(ctx context.Context, method string) error {
	return w.checkRoutedWake(ctx, method)
}
func (w historyWire) ApplyQueuedRoutedWake(ctx context.Context, to string, params map[string]any) (context.Context, error) {
	wake, err := w.queuedRoutedWake(ctx, to, params)
	if err != nil || wake == nil {
		return ctx, err
	}
	return context.WithValue(ctx, routedWakeKey{}, *wake), nil
}
func (w historyWire) ApplyStoredRoutedWake(ctx context.Context, raw json.RawMessage) (context.Context, error) {
	var wake routedWake
	if err := json.Unmarshal(raw, &wake); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, routedWakeKey{}, wake), nil
}
func (w historyWire) FingerprintSegmentTurn(ctx context.Context, params map[string]any) error {
	return w.fingerprintSegmentTurn(ctx, params)
}
func (w historyWire) FollowHandoffEnded(c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	w.followHandoffEnded(c, op, reason)
}
func (w historyWire) ManagerOriginDecision(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool) {
	return w.managerOriginDecision(ctx, machine, session, startOrigin, newConversation)
}
func (w historyWire) NoteConversationSpaces(ctx context.Context, rows []db.ConversationSpace) {
	w.noteConversationSpaces(ctx, rows)
}
func (w historyWire) PrepareSpaceOnce(ctx context.Context, machine, space string, onlyChanged, requireSkills bool) (string, bool, error) {
	return w.prepareSpaceOnce(ctx, machine, space, onlyChanged, requireSkills)
}
func (w historyWire) PutSessionProcess(ctx context.Context, leader bool, params map[string]any) {
	w.settings(ctx).Process.PutSession(leader, params)
}
func (w historyWire) PutCompactWindow(ctx context.Context, machine, sid string, params map[string]any, tracked bool) {
	putMainCompactWindow(ctx, w.Service, w.settings(ctx), machine, sid, params, tracked)
}
func (w historyWire) CompactRole(ctx context.Context, machine, sid string) string {
	return w.compactRole(ctx, w.settings(ctx), machine, sid)
}
func (w historyWire) PutCacheKeepalive(ctx context.Context, machine, id string, main bool, params map[string]any) {
	w.putCacheKeepalive(ctx, machine, id, main, params)
}
func (w historyWire) PutSupervisionInstructions(ctx context.Context, machine, id string, params map[string]any) error {
	return w.putSupervisionInstructions(ctx, machine, id, params)
}
func (w historyWire) ResumeSetupRelays(ctx context.Context, machine, sid string) {
	w.resumeSetupRelays(ctx, machine, sid)
}
func (w historyWire) RetireOpenPlans(ctx context.Context, rotation string) {
	w.retireOpenPlans(ctx, rotation)
}
func (w historyWire) StartPermissionModeSupported(ctx context.Context, machine, used, mode string) bool {
	return w.startPermissionModeSupported(ctx, machine, used, mode)
}
func (w historyWire) SyncAgyIdleCompactionToNodes(ctx context.Context) {
	w.syncAgyIdleCompactionToNodes(ctx)
}
func (w historyWire) ConversationModelSource(ctx context.Context, machine, id string) modelhttp.Source {
	return w.conversationModelSource(ctx, machine, id)
}
func (w historyWire) ResetStanding(machine, sid string)     { w.live.standing.Reset(machine, sid) }
func (w historyWire) SegmentSkillsMissingError() error      { return errSegmentSkillsMissing }
func (w historyWire) StandalonePermissionStaleError() error { return errStandalonePermissionStale }

func (w historyWire) Settings(ctx context.Context) devicewire.SwitchSettings {
	cfg := w.settings(ctx)
	return devicewire.SwitchSettings{
		MachineID:              wireids.MachineID(cfg.MachineID),
		Main:                   cfg.Main,
		BackgroundSupervisor:   cfg.BackgroundSupervisor,
		Launcher:               cfg.Launcher,
		MainRouteMachine:       cfg.mainRouteMachine(),
		CarryByReference:       cfg.Carry.ByReference(),
		PromptWorkGuide:        cfg.Prompt.WorkGuide(),
		MainSupervisesOwnTasks: cfg.MainSupervisesOwnTasks != nil && *cfg.MainSupervisesOwnTasks,
	}
}
