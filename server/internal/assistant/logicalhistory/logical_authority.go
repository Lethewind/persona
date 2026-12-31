package logicalhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/toolnodewait"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"slices"
	"time"
)

func CheckReservedWebBundleSessions(ids ...string) error {
	if slices.ContainsFunc(ids, extwire.IsWebBundleReviewSession) {
		return i18n.Err("web-bundle.restricted_session")
	}
	return nil
}

type LogicalAuthenticatedKey struct{}

// logicalAuthenticated is an immutable proof that a call came from the active segment of a logical conversation at
// Epoch, checked against Postgres in one short read (#18578). Live is closed when the verifying call returns: a
// goroutine that outlives it is verified again instead of inheriting the proof. LogicalAuthenticated is the exported
// alias the root's context carries.
type logicalAuthenticated struct {
	Machine, Session, PhysicalMachine, PhysicalSession string
	Epoch                                              int64
	Live                                               <-chan struct{}
}

// LogicalAuthenticated is the exported name for the proof the root's request context carries.
type LogicalAuthenticated = logicalAuthenticated

// Current reports whether the verifying call is still running.
func (a LogicalAuthenticated) Current() bool {
	if a.Live == nil {
		return false
	}
	select {
	case <-a.Live:
		return false
	default:
		return true
	}
}

func (s *Component) Tool(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	if extwire.IsWebBundleReviewSession(call.SessionID) {
		return proto.TextResult(i18n.T(s.host.Lang(ctx), "web-bundle.restricted_session"), true)
	}
	ctx = toolnodewait.AsToolCall(s.devices.ModuleRuntime().Capture(ctx)) // a model waits on it: its node calls are bounded
	if caller, ok := ctx.Value(LogicalAuthenticatedKey{}).(LogicalAuthenticated); ok && caller.Machine == call.MachineID && caller.Session == call.SessionID {
		if caller.Current() {
			return s.devices.Tool(ctx, call)
		}
		call.MachineID, call.SessionID = caller.PhysicalMachine, caller.PhysicalSession
	}
	machine, session, c, err := s.devices.LogicalCaller(ctx, call.MachineID, call.SessionID)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if c == nil {
		return s.devices.Tool(ctx, call)
	}
	st := s.host.Store().(LogicalConversationStore)
	current, err := CheckLogicalEpoch(ctx, st, machine, session, c.Epoch)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	active, ok := current.Active()
	if !ok || !s.devices.PhysicalSameMachine(active.MachineID, call.MachineID) || active.SessionID != call.SessionID {
		return proto.TextResult(s.host.Refusal(ctx, "retired").Error(), true)
	}
	// No transaction stays open while the tool runs: its node calls take their own leases at the boundary.
	live := make(chan struct{})
	defer close(live)
	verified := LogicalAuthenticated{machine, session, call.MachineID, call.SessionID, current.Epoch, live}
	call.MachineID, call.SessionID = machine, session
	return s.devices.Tool(context.WithValue(ctx, LogicalAuthenticatedKey{}, verified), call)
}

type LogicalNodeHandler func(context.Context, string, string, json.RawMessage) (any, bool, error)

type LogicalInteractionStore interface {
	ReserveConversationInteraction(context.Context, proto.Interaction, string, string, string, string, int64) error
	ConversationInteraction(context.Context, string) (*db.ConversationInteractionRoute, error)
	FinishConversationInteraction(context.Context, string) error
}

func (s *Component) LogicalNodeRequest(ctx context.Context, machine, method string, raw json.RawMessage, next LogicalNodeHandler) (any, bool, error) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return next(ctx, machine, method, raw)
	}
	var session string
	_ = json.Unmarshal(envelope["session_id"], &session)
	var ix proto.Interaction
	if method == "interaction.create" {
		_ = json.Unmarshal(envelope["interaction"], &ix)
		session = ix.SessionID
	}
	if session == "" {
		return next(ctx, machine, method, raw)
	}
	rootMachine, rootSession, c, err := s.devices.LogicalCaller(ctx, machine, session)
	if err != nil {
		return nil, true, err
	}
	if c == nil {
		return next(ctx, machine, method, raw)
	}
	var out any
	var handled bool
	st := s.host.Store().(LogicalConversationStore)
	// One short read authenticates the caller; nothing is held while the request runs or a person answers its
	// card. A pending card fences a switch in SQL (interactions.status='pending'), and a send's own lease fences
	// the physical delivery it carries.
	current, err := CheckLogicalEpoch(ctx, st, rootMachine, rootSession, c.Epoch)
	reserved := false
	if err == nil {
		err = s.logicalProjectNodeRequest(ctx, current, rootMachine, rootSession, machine, session, method, envelope, &ix)
		reserved = err == nil && method == "interaction.create"
	}
	if reserved {
		defer func() {
			if !s.LogicalInteractionStillPending(ix.ID, out) {
				if routes, ok := s.host.Store().(LogicalInteractionStore); ok {
					cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
					defer cancel()
					_ = routes.FinishConversationInteraction(cleanup, ix.ID)
				}
			}
		}()
	}
	if err == nil {
		var projected json.RawMessage
		projected, err = json.Marshal(envelope)
		if err == nil {
			func() {
				live := make(chan struct{})
				defer close(live)
				verified := LogicalAuthenticated{rootMachine, rootSession, machine, session, current.Epoch, live}
				authorized := context.WithValue(ctx, LogicalAuthenticatedKey{}, verified)
				if method == "assistant.context" && current.ClearFloorSeq != nil {
					if seat, _ := s.supervision.ActiveSupervisor(ctx, rootSession); !seat.IsSpace() {
						authorized, err = s.directionClearContext(authorized, st, current)
					}
				}
				if err == nil {
					out, handled, err = next(authorized, rootMachine, method, projected)
				}
			}()
		}
		if err == nil && method == "interaction.create" {
			// Automatic grants need the same final authority check as UI answers.
			// A switch may have started while the request prepared its card.
			var now *db.LogicalConversation
			if now, err = CheckLogicalEpoch(ctx, st, rootMachine, rootSession, c.Epoch); err == nil {
				err = s.LogicalSegmentCurrent(ctx, now, machine, session, true)
			}
			if err != nil {
				out = nil
			}
		}
	}
	return out, handled || err != nil, err
}

// LogicalInteractionStillPending reports whether an interaction reserved by
// interaction.create remains pending after the RPC returns (for example a
// detached approval in approvalWaitingWindow, a polling replay returning
// Pending: true, a resumable card in orphan reconnect grace, or an existing
// live occurrence preserved after a reused-ID rejection).
func (c *Component) LogicalInteractionStillPending(id string, out any) bool {
	if res, ok := out.(proto.Resolution); ok && res.Pending {
		return true
	}
	if id == "" {
		return false
	}
	return c.supervision.FleetInteractionLive(id)
}

// LogicalSegmentCurrent refuses unless (machine, session) is still c's active segment and, when switching matters,
// no switch is under way.
func (s *Component) LogicalSegmentCurrent(ctx context.Context, c *db.LogicalConversation, machine, session string, noSwitch bool) error {
	active, ok := c.Active()
	if !ok || !s.devices.PhysicalSameMachine(active.MachineID, machine) || active.SessionID != session {
		return s.host.Refusal(ctx, "retired")
	}
	if noSwitch && c.Switch != nil && c.Switch.Phase != "active" {
		return s.host.Refusal(ctx, "busy")
	}
	return nil
}

// logicalProjectNodeRequest checks a node request against current and rewrites envelope to the public root:
// an interaction's route is reserved, a tool call's permission proof is rebound or dropped.
func (c *Component) logicalProjectNodeRequest(ctx context.Context, current *db.LogicalConversation, rootMachine, rootSession, machine, session, method string, envelope map[string]json.RawMessage, ix *proto.Interaction) error {
	if err := c.LogicalSegmentCurrent(ctx, current, machine, session, false); err != nil {
		return err
	}
	if method == "interaction.create" {
		if err := c.supervision.ReservedCardError(*ix); err != nil {
			return err
		}
		if current.Switch != nil && current.Switch.Phase != "active" {
			return c.host.Refusal(ctx, "busy")
		}
		// Keep the authenticated physical destination apart from public identity.
		if routes, ok := c.host.Store().(LogicalInteractionStore); ok {
			if err := routes.ReserveConversationInteraction(ctx, *ix, rootMachine, rootSession, machine, session, current.Epoch); err != nil {
				return err
			}
		}
		ix.MachineID, ix.SessionID = rootMachine, rootSession
		envelope["interaction"], _ = json.Marshal(*ix)
		return nil
	}
	// Verify permission against the authenticated physical call before
	// translating its session identity for logical tool dispatch.
	if method == "mcp.call" {
		var permission proto.SourcePermission
		_ = json.Unmarshal(envelope["source_permission"], &permission)
		var name string
		_ = json.Unmarshal(envelope["name"], &name)
		if permission.Matches(session, name, envelope["args"]) {
			permission.Session = rootSession
			envelope["source_permission"], _ = json.Marshal(permission)
		} else {
			// A proof already naming the public root was never bound to
			// this physical caller; it must not become valid after remap.
			delete(envelope, "source_permission")
		}
	}
	envelope["session_id"], _ = json.Marshal(rootSession)
	return nil
}

func (s *Component) LogicalInteractionAnswer(ctx context.Context, id string, r proto.Resolution, next func() error) error {
	routes, ok := s.host.Store().(LogicalInteractionStore)
	if !ok {
		return next()
	}
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	route, err := routes.ConversationInteraction(lookup, id)
	cancel()
	if err != nil {
		return err
	}
	if route == nil {
		return next()
	}
	st := s.host.Store().(LogicalConversationStore)
	// The answer travels to the node under a short control lease: no switch can begin between this check and its
	// delivery, and no connection is held while it goes (#18578).
	lease, c, err := s.AcquireLogicalLease(ctx, st, route.MachineID, route.SessionID, route.Epoch, db.LeaseControl, "interaction.answer", "", false)
	if err != nil {
		return err
	}
	defer lease.Release()
	if err := s.LogicalSegmentCurrent(ctx, c, route.PhysicalMachine, route.PhysicalSession, true); err != nil {
		return err
	}
	return next()
}

// AnswerNode answers a computer's request (devices.Options.Answer): what the assistant answers itself, then the
// interactions and the MCP tools. trust refuses a computer that may ask for nothing yet. A message waits for its live
// context only so long (contextbudget), these checks included.
func (c *Component) AnswerNode(ctx context.Context, machine, method string, params json.RawMessage, trust func(context.Context, string) error) (any, bool, error) {
	answer := func(ctx context.Context) (any, bool, error) {
		if err := trust(ctx, machine); err != nil {
			return nil, true, err
		}
		if out, ok, err := c.NodeAnswer(ctx, machine, method, params); ok {
			return out, ok, err
		}
		return c.NodeRequest(ctx, machine, method, params)
	}
	if method == assistantwire.MethodContext {
		return c.contexts.Answer(db.Send(ctx), machine, params, c.host.Logf, answer)
	}
	return answer(ctx)
}

func (c *Component) NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return c.LogicalNodeRequest(ctx, machine, method, params, c.devices.NodeAnswer)
}

func (c *Component) NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	if method == assistantwire.NodeTerminalReclaim {
		return c.devices.NodeRequest(ctx, machine, method, params)
	}
	if method == assistantwire.NodeHeldRefused {
		return c.heldRefused(ctx, machine, params)
	}
	// A direction or quiet-send request's session_id names the outside coding Agent it reports for (#8236), files
	// (#22440), reads the filing of (#33333) or references (#22439), never the calling conversation, so it is not
	// remapped or refused as a logical caller.
	if method == "direction.create" || method == "direction.progress" || method == "direction.file" ||
		method == assistantwire.MethodDirectionFiling || method == "conversation.quiet_send" || method == assistantwire.MethodConversationDaemonAlert {
		return c.devices.NodeRequest(ctx, machine, method, params)
	}
	return c.LogicalNodeRequest(ctx, machine, method, params, c.devices.NodeRequest)
}

// heldRefused names a refused message's conversation as the owner knows it, also when the segment it was sent to is retired: that
// is one of the reasons it was refused.
func (c *Component) heldRefused(ctx context.Context, machine string, params json.RawMessage) (any, bool, error) {
	var q assistantwire.HeldRefused
	if err := json.Unmarshal(params, &q); err != nil {
		return nil, true, err
	}
	_, _, logical, err := c.devices.LogicalCaller(ctx, machine, string(q.SessionID))
	if logical != nil {
		machine, q.SessionID = logical.MachineID, wireids.SessionID(logical.SessionID)
	} else if err != nil {
		return nil, true, err
	}
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, true, err
	}
	return c.devices.NodeRequest(ctx, machine, assistantwire.NodeHeldRefused, raw)
}

// Publication occurs after the ordinary card pipeline has validated and cleaned
// node input, expiry, Always policy and privacy. A route-only reservation is not
// an approval: if a switch wins before publication, no actionable card appears.
func (s *Component) LogicalPublishInteraction(ctx context.Context, ix proto.Interaction) (bool, error) {
	caller, authenticated := ctx.Value(LogicalAuthenticatedKey{}).(LogicalAuthenticated)
	if !authenticated || caller.Machine != ix.MachineID || caller.Session != ix.SessionID {
		// Ordinary and manager-owned cards keep their existing lifetime,
		// including owner proposals whose caller has already disconnected.
		return false, nil
	}
	routes, ok := s.host.Store().(LogicalInteractionStore)
	if !ok {
		return false, nil
	}
	route, err := routes.ConversationInteraction(ctx, ix.ID)
	if err != nil || route == nil {
		return false, err
	}
	if !s.devices.PhysicalSameMachine(caller.PhysicalMachine, route.PhysicalMachine) || caller.PhysicalSession != route.PhysicalSession || caller.Epoch != route.Epoch {
		return false, s.host.Refusal(ctx, "retired")
	}
	sameOwnerOperation := func(other proto.Interaction) bool {
		return s.supervision.PersistentOwnerProposal(ix) && s.supervision.PersistentOwnerProposal(other) &&
			ix.MachineID == other.MachineID && ix.SessionID == other.SessionID &&
			ix.ApprovalBatchID == other.ApprovalBatchID && ix.ApprovalItemID == other.ApprovalItemID
	}
	sameOccurrence := func(other proto.Interaction) bool {
		// Legacy zero-time non-resumable duplicates retain ID-only joining.
		return (!ix.Detachable && ix.CreatedAt.IsZero()) || askround.SameOccurrence(ix, other) || sameOwnerOperation(other)
	}
	liveIX, liveLocal, liveGraceEnded, live := s.supervision.FleetInteraction(ix.ID)
	if live {
		if liveLocal || !sameOccurrence(liveIX) {
			return false, fmt.Errorf("%w: %s", askround.ErrInteractionIDReused, ix.ID)
		}
		if liveGraceEnded {
			return false, nil
		}
	}
	st := s.host.Store().(LogicalConversationStore)
	cards, ok := s.host.Store().(interface {
		InteractionRecord(context.Context, string) (*db.InteractionRecord, error)
		InsertInteractionOccurrence(context.Context, proto.Interaction) error
		FinishInteractionOccurrence(context.Context, proto.Interaction, string, *proto.Resolution) (bool, bool, error)
	})
	if !ok {
		return false, s.host.Refusal(ctx, "unavailable")
	}
	fresh := false
	// A short control lease covers the read-check-insert below: a switch cannot begin between the freshness check
	// and the insertion, and once the pending card is in, it fences the switch itself. Only database statements
	// run under it; no transaction stays open.
	lease, c, err := s.AcquireLogicalLease(ctx, st, route.MachineID, route.SessionID, route.Epoch, db.LeaseControl, "interaction.publish", "", false)
	if err != nil {
		return false, err
	}
	defer lease.Release()
	err = func() error {
		if ix.MachineID != route.MachineID || ix.SessionID != route.SessionID {
			return s.host.Refusal(ctx, "retired")
		}
		if err := s.LogicalSegmentCurrent(ctx, c, route.PhysicalMachine, route.PhysicalSession, true); err != nil {
			return err
		}
		record, err := cards.InteractionRecord(ctx, ix.ID)
		if err != nil {
			return err
		}
		// A genuinely new occurrence replacing terminal history must announce;
		// only a replay of the same pending occurrence is restart restoration.
		fresh = record == nil || (record.Status != "pending" && !sameOccurrence(record.Interaction))
		if record != nil && record.Status == "pending" && !sameOccurrence(record.Interaction) {
			return fmt.Errorf("%w: %s", askround.ErrInteractionIDReused, ix.ID)
		}
		if ix.Kind == proto.IxElicitation && !s.supervision.ElicitationReachable(ix) {
			if live {
				// The fleet resolver participates in the live answer claim and owns
				// legacy zero-time resolution; never contradict it with a DB write.
				return nil
			}
			if record != nil && record.Status == "pending" {
				completed := ix
				if !ix.Detachable && ix.CreatedAt.IsZero() {
					completed = record.Interaction
				}
				matched, _, err := cards.FinishInteractionOccurrence(ctx, completed, "dismissed", &proto.Resolution{Dismiss: true})
				if err != nil {
					return err
				}
				if !matched {
					return fmt.Errorf("%w: %s", askround.ErrInteractionIDReused, ix.ID)
				}
			}
			return nil
		}
		if record != nil && record.Status != "pending" && sameOccurrence(record.Interaction) &&
			(record.Status != "cancelled" || record.Resolution != nil || ix.Resumable) {
			// A terminal outcome for this exact operation wins over a replay whose
			// display timestamp was refreshed. Only a different occurrence may
			// replace terminal history, apart from the legacy cancelled reopen.
			return nil
		}
		if err := cards.InsertInteractionOccurrence(ctx, ix); err != nil {
			return err
		}
		// The conditional upsert cannot replace a different pending winner.
		// Reading the winner back closes the freshness-read/insertion gap.
		record, err = cards.InteractionRecord(ctx, ix.ID)
		if err != nil {
			return err
		}
		if record == nil || !sameOccurrence(record.Interaction) {
			return fmt.Errorf("%w: %s", askround.ErrInteractionIDReused, ix.ID)
		}
		return nil
	}()
	return fresh, err
}
