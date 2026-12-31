package logicalhistory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/undeliveredbg"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"maps"
	"slices"
	"strings"
	"time"
)

func KnownSegmentTarget(target devicewire.SegmentTarget) bool {
	return target.Registered && target.Prepare && proto.AssistantEngineKind(target.Engine) != ""
}

func isMainSession(settings devicewire.SwitchSettings, machine, session string) bool {
	return session != "" && settings.Main == session && machine != "" && settings.MainRouteMachine == machine
}

func (c *Component) sameMachine(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if c.devices != nil && c.devices.DeviceLayer() != nil {
		return c.devices.PhysicalSameMachine(a, b)
	}
	return a == b
}

// LogicalRoleRequired reports whether conversation id requires supervision-policy support on its execution target.
func (sw *Component) LogicalRoleRequired(ctx context.Context, machine, id string) (bool, error) {
	policy, err := sw.supervision.SupervisionInstructions(ctx, machine, id)
	if err != nil {
		return false, err
	}
	cfg := sw.platform.Settings(ctx)
	return policy != "" || sw.supervision.SupervisionRoleOf(ctx, id).IsLeader() || id == cfg.BackgroundSupervisor || id == cfg.Main && cfg.MainSupervisesOwnTasks, nil
}

// ConversationExecutionViewWith derives the switch/relay execution view for one conversation using a pre-captured
// authoritative pending-interaction inventory.
func (sw *Component) ConversationExecutionViewWith(ctx context.Context, machine, id string, row proto.Session, fresh bool, pending []proto.Interaction, logicalSwitchPending bool) reconcile.ExecutionView {
	mq, known, draining, held, rec, blocker, compactPending := sw.delivery.RelayExecutionSnapshot(ctx, machine, id, fresh)
	hasPending := slices.ContainsFunc(pending, func(ix proto.Interaction) bool { return ix.SessionID == id && sw.sameMachine(ix.MachineID, machine) }) || compactPending
	return reconcile.DeriveConversationState(reconcile.NewConversationSignals(row, hasPending, mq, known, draining, logicalSwitchPending, false, rec, blocker).Held(held && !draining))
}

// ConversationExecutionView derives the execution view using the live authoritative pending-interaction inventory.
func (sw *Component) ConversationExecutionView(machine, id string, row proto.Session, fresh bool, logicalSwitchPending ...bool) reconcile.ExecutionView {
	var pending []proto.Interaction
	if sw.supervision != nil {
		pending = sw.supervision.PendingInteractions()
	}
	return sw.ConversationExecutionViewWith(context.Background(), machine, id, row, fresh, pending, len(logicalSwitchPending) > 0 && logicalSwitchPending[0])
}

// ConversationSwitchBusy reports whether conversation id on machine is currently busy for switching.
func (sw *Component) ConversationSwitchBusy(machine, id string, row proto.Session) bool {
	return sw.ConversationExecutionView(machine, id, row, false).BusyForSwitch()
}

const logicalSweepAdvanceLimit = 4

// The loop is independent of the switch-enable setting: disabling new switches must not strand existing routing.
var SwitchPrepareLimit = 5 * time.Minute
var SummaryTimeout = 60 * time.Second

func sessionEngineAgent(row proto.Session) string { return proto.SessionEngineAgent(row) }

func (sw *Component) LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return convswitch.PickConversation(ctx, sw.host.Store(), sw.devices.RootMachine(machine, session), session)
}

func (sw *Component) LogicalUpdatePick(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	if st, ok := sw.host.Store().(LogicalPickStore); ok || models.UnscopedReset(ctx) {
		return sw.updateSegmentPick(ctx, st, session, change)
	}
	return false, nil
}

func (sw *Component) Inspect(ctx context.Context, k convswitch.OperationKey, row proto.Session) (convswitch.SwitchSnapshot, error) {
	m, id, _, _ := k.Address()
	root, c, err := sw.SwitchSource(ctx, sw.switchStore(), m, id)
	if err != nil {
		return convswitch.SwitchSnapshot{}, err
	}
	// The root is on m's computer: the switch compares what it reads under the id it was asked for.
	if c != nil && root != m {
		asked := *c
		asked.MachineID, c = m, &asked
	}
	if sw.devices.SameConversationMachine(id, row.MachineID, m) {
		row.MachineID = m
	}
	snap, err := k.InspectPick(ctx, sw.models.Models(), row, c, models.ExecutionNow(m, row, c))
	if err != nil {
		return convswitch.SwitchSnapshot{}, err
	}
	return snap.WithVisitor(sw.supervision.IsConfirmedVisitor(ctx, m, id)), nil
}

func (sw *Component) Begin(ctx context.Context, machine, id string, req convswitch.LogicalSwitchRequest) (convswitch.Receipt, error) {
	return sw.beginWithBinding(ctx, machine, id, req, nil)
}

func (sw *Component) Apply(ctx context.Context, q convswitch.ConditionalSwitch) (convswitch.Receipt, error) {
	m, id, _, _ := q.Operation().Address()
	row, err := q.SourceRow(sw.host.Session(ctx, m, id))
	if err != nil {
		return convswitch.Receipt{}, err
	}
	now, err := sw.Inspect(ctx, q.Operation(), row)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	modelsNow := sw.models.Models()
	if err := q.Check(ctx, modelsNow, now); err != nil {
		return convswitch.Receipt{}, err
	}
	if q.Reset() {
		var dropped models.ModelPick
		var had bool
		err := sw.updatePick(models.WithPickMachine(q.PickContext(ctx, ""), m), id, func(p models.ModelPick, has bool) (*models.ModelPick, bool) {
			dropped, had = p, has
			return nil, true
		})
		if err != nil {
			return convswitch.Receipt{}, err
		}
		modelsNow.DropConversationPin(ctx, id, dropped, had)
		return q.Operation().Accepted(""), nil
	}
	level := q.Level(modelsNow.ExecDecl(ctx))
	if level != models.SwitchHandoff {
		pickCtx := q.PickContext(ctx, level)
		pick, err := modelsNow.PlanModelPick(pickCtx, id, m, q.Pick(), sw.host.Lang(ctx), assistantwire.ModelPickSourceSwitch)
		if err == nil {
			err = sw.updatePick(models.WithPickMachine(pickCtx, pick.MachineID), id, func(models.ModelPick, bool) (*models.ModelPick, bool) {
				return &pick, true
			})
		}
		if err == nil {
			sw.LogicalChanged()
			sw.historyFeed.HistoryWake()
			return q.Operation().Accepted(level), nil
		}
		if !q.NeedsHandoff(level, err) {
			return convswitch.Receipt{}, err
		}
	}
	return sw.Begin(ctx, m, id, q.Handoff())
}

// updatePick commits a switch directly without calling back through models.UpdateModelPick.

func (sw *Component) updatePick(ctx context.Context, id string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) error {
	if st, ok := sw.switchStore().(LogicalPickStore); ok {
		if handled, err := sw.updateSegmentPick(ctx, st, id, change); handled {
			return err
		}
	}
	return sw.models.Models().CommitOriginalModelPick(ctx, id, change)
}

// updateSegmentPick writes switched segments and passes routed resets to the original pick book.

func (sw *Component) updateSegmentPick(ctx context.Context, st LogicalPickStore, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	c, machine, err := convswitch.PickRoot(ctx, st, sw.PhysicalDevices(), models.PickMachine(ctx), session, func() (string, bool, error) {
		return sw.spaces.LookupConversationMachine(ctx, session)
	})
	if err != nil {
		return true, err
	}
	var a logwire.Segment
	if c != nil {
		a, _ = c.Active()
	}
	if a.Ordinal <= 1 {
		if machine != "" && models.UnscopedReset(ctx) {
			return true, sw.models.Models().CommitOriginalModelPick(models.WithPickMachine(ctx, machine), session, change)
		}
		return false, nil
	}
	route := c.Route(a.ID)
	old := models.ModelPick{MachineID: c.MachineID, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, Runtime: route.Runtime, Channel: route.Channel}
	next, changed := change(old, true)
	if !changed {
		return true, nil
	}
	picked := next != nil
	if next == nil {
		follows, purpose := sw.models.FollowsDefault(ctx, c.MachineID, session)
		follows = follows || models.FollowDefaultsReset(ctx)
		r := sw.models.Models().ResetLogicalPick(ctx, purpose, follows, c.MachineID, a.MachineID, a.Launcher, a.Engine, route.Runtime, route.Channel, sw.models.SegmentEngine(ctx, a.MachineID))
		if models.RemovedLauncherPrune(ctx) && !follows && r.Launcher == a.Launcher {
			return true, nil
		}
		next = &r
	}
	if !sw.devices.SameConversationMachine(session, next.MachineID, c.MachineID) {
		return true, db.ErrConversationEpoch
	}
	if picked || next.Launcher != a.Launcher {
		target, err := sw.models.LogicalTarget(ctx, a.MachineID, next.Launcher, "")
		if err != nil {
			return true, err
		}
		if target.Engine != a.Engine || sw.models.Models().LeavesPrivateProfile(ctx, old, *next) {
			return true, sw.host.Refusal(ctx, "explicit_switch_required") // a handoff, never a pick every send refuses
		}
	}
	if err = st.SetConversationPick(ctx, c.MachineID, session, c.Epoch, db.ConversationPick{Switch: models.SwitchPick(ctx), Launcher: next.Launcher, Runtime: next.Runtime, Channel: next.Channel, Model: next.Model, Effort: next.Effort}); err != nil {
		return true, err
	}
	if picked {
		sw.models.Models().DropFollowMark(ctx, session)
	}
	sw.LogicalChanged()
	sw.host.Publish(ctx)
	sw.spaces.ResumeSetupRelays(ctx, "", session)
	return true, nil
}

func (sw *Component) Observe(ctx context.Context, k convswitch.OperationKey) (convswitch.Receipt, error) {
	m, id, operation, _ := k.Address()
	m, err := sw.SwitchMachine(ctx, m, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	op, err := sw.switchStore().ConversationSwitch(ctx, m, id, operation)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if op == nil {
		return k.RecoverPick(ctx, sw.models.Models())
	}
	var blocked *db.ConversationInput
	if k.NeedsInput(op.Phase) {
		c, err := sw.switchStore().LogicalConversation(ctx, m, id)
		if err != nil {
			return convswitch.Receipt{}, err
		}
		blocked = sw.LogicalBlockedInput(ctx, sw.switchStore(), c)
	}
	var handoff json.RawMessage
	if k.NeedsSummary() {
		handoff, _, _ = sw.switchStore().ConversationPreparation(ctx, m, id, operation)
	}
	return convswitch.HandoffReceipt(op, blocked, handoff), nil
}

func (sw *Component) CancelBeforeActivation(ctx context.Context, k convswitch.OperationKey, reason string) (convswitch.Receipt, error) {
	m, id, operation, epoch := k.Address()
	m, err := sw.SwitchMachine(ctx, m, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	cancelled, err := sw.switchStore().CancelConversationSwitch(ctx, m, id, operation, epoch, reason)
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return convswitch.Receipt{}, nil
	}
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if !cancelled {
		op, err := sw.switchStore().ConversationSwitch(ctx, m, id, operation)
		if err != nil {
			sw.host.Logf("conversations_switch %s: cancel check: %v", operation, err)
			return convswitch.Receipt{}, nil
		}
		if op == nil || op.Phase != "rejected" || op.Error != reason {
			return k.CancelLost(), nil
		}
	}
	sw.AfterLogicalSwitchCancel(ctx, sw.switchStore(), m, id)
	return k.Accepted(""), nil
}

// The store checks for real input under the same row lock that accepts the operation.

func (sw *Component) AcceptIdle(ctx context.Context, k convswitch.OperationKey) (convswitch.Receipt, error) {
	m, id, operation, epoch := k.Address()
	m, err := sw.SwitchMachine(ctx, m, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	accepted, err := sw.switchStore().AcceptIdleConversationSwitch(ctx, m, id, operation, epoch)
	if err != nil || !accepted {
		return convswitch.Receipt{}, err
	}
	sw.LogicalChanged()
	return k.Accepted(models.SwitchHandoff), nil
}

func (sw *Component) BeginLogicalSwitchWithBinding(ctx context.Context, machine, id string, p convswitch.LogicalSwitchRequest, binding *models.BindingSnapshot) (convswitch.Receipt, error) {
	return sw.beginWithBinding(ctx, machine, id, p, binding)
}

func (sw *Component) beginWithBinding(ctx context.Context, machine, id string, p convswitch.LogicalSwitchRequest, binding *models.BindingSnapshot) (convswitch.Receipt, error) {
	st, ok := sw.host.Store().(LogicalSwitchStore)
	if !ok {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	if !sw.platform.SegmentsEnabled(ctx) {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "disabled")
	}
	if machine == "" || id == "" || p.OperationID == "" || len(p.OperationID) > 128 || p.ExpectedEpoch < 1 {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	if p.Carry != assistantwire.SegmentCarryUnset && (!p.Carry.Valid() || !p.FreshSegment) {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	machine, c, err := sw.SwitchSource(ctx, st, machine, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	old, err := st.ConversationSwitch(ctx, machine, id, p.OperationID)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if old != nil && p.Carry.Valid() {
		return p.ReplayNewSegment(old)
	}
	var row proto.Session
	var known bool
	fresh := p.NeedsFreshSegmentExecution()
	if fresh {
		if row, known = sw.host.Session(ctx, machine, id); !known && (c == nil || c.Epoch <= 1) {
			return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
		}
		p.ApplyFreshSegmentExecution(models.ExecutionNow(machine, row, c))
	}
	p, err = sw.specSwitchRequest(ctx, p)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if p.MachineID == "" || p.Launcher == "" {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	if old != nil {
		return p.Replay(old)
	}
	if !fresh {
		row, known = sw.host.Session(ctx, machine, id)
	}
	if !known && !p.AllowOfflineSource || known && (!row.Assistant || row.PaneID != "") {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	if sw.supervision.IsConfirmedVisitor(ctx, machine, id) {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, convswitch.ReasonVisitorSession)
	}
	if p.Carry.Valid() { // settled offline/placeholder sources may rotate (#35614); unknown stays fail-closed
		_, guest, guestErr := sw.supervision.GuestOf(ctx, machine, id)
		if guestErr != nil || guest || id == sw.platform.Settings(ctx).Main || id == sw.platform.Settings(ctx).BackgroundSupervisor || row.Archived || row.IsDeleted() ||
			row.Status == proto.StatusUnknown {
			return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
		}
	}
	if !p.AllowOfflineSource && sw.ConversationExecutionView(machine, id, row, fresh || p.FreshSegment || p.AutoFreshSegment).BusyForSwitch() {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "busy")
	}
	target, err := sw.models.LogicalTarget(ctx, p.MachineID, p.Launcher, "")
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if health, bad := convswitch.UnusableForSwitchStart(ctx, sw.models.Models(), p.MachineID, p.Launcher); bad {
		return convswitch.Receipt{}, convswitch.UnhealthyTargetRefusal(ctx, sw.models.Models(), p.MachineID, p.Launcher, health)
	}
	p.ConfigDir, err = sw.models.Models().SwitchConfigDir(ctx, target.Engine, p.ConfigDir)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	request, err := json.Marshal(p)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	role, err := sw.LogicalRoleRequired(ctx, machine, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if (role || p.AllowOfflineSource) && !target.SupervisionPolicy {
		return convswitch.Receipt{}, sw.supervision.SupervisionRuntimeRefusal(ctx, p.MachineID)
	}
	if p.AllowOfflineSource && !sw.spaces.MachineFallbackValid(ctx, machine, id, c, p) {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	if c == nil {
		if p.ExpectedEpoch != 1 {
			return convswitch.Receipt{}, sw.host.Refusal(ctx, "unknown_engine")
		}
		c, err = sw.AdoptLogicalSwitchSource(ctx, st, machine, id, row, known, p.AllowOfflineSource)
		if err != nil {
			return convswitch.Receipt{}, err
		}
	}
	if c == nil || c.Deleted || c.MachineID != machine || c.SessionID != id {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "private_segment")
	}
	a, ok := c.Active()
	if !ok {
		return convswitch.Receipt{}, sw.host.Refusal(ctx, "unavailable")
	}
	if binding != nil {
		if err := sw.models.Models().CheckBinding(ctx, *binding); err != nil {
			return convswitch.Receipt{}, err
		}
	}
	op := db.ConversationSwitch{OperationID: p.OperationID, ExpectedEpoch: p.ExpectedEpoch, SourceSegment: a.ID, Request: request, ExpectedPickRevision: p.ExpectedPickRevision}
	if c.Switch != nil && p.ExpectedEpoch == c.Epoch && binding == nil && !p.AllowOfflineSource && !p.AutoFreshSegment &&
		sw.IdleSwitchTarget(ctx, c, sw.platform.Convswitch()) {
		op.ReplaceIdleOperation = c.Switch.OperationID
	}
	if err = st.BeginConversationSwitch(ctx, machine, id, op); err != nil {
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return convswitch.Receipt{}, sw.host.Refusal(ctx, "busy")
		}
		return convswitch.Receipt{}, err
	}
	sw.LogicalChanged()
	sw.historyFeed.HistoryWake()
	return convswitch.Started(p.OperationID, "preparing", c.Epoch), nil
}

func (sw *Component) AdoptLogicalSwitchSource(ctx context.Context, st LogicalConversationStore, machine, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error) {
	var err error
	var historyGen string
	var sourceEngine, sourceLauncher string
	if known && models.AssistantKind(sessionEngineAgent(row)) != "" {
		sourceEngine, sourceLauncher = proto.AssistantExecutionIdentity(sessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher), row.Launcher
	}
	if !offlineSource {
		if models.AssistantKind(sessionEngineAgent(row)) == "" {
			return nil, sw.host.Refusal(ctx, "unknown_engine")
		}
		var page durablehistory.Page
		if err = sw.PhysicalCall(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": id, "limit": 1, "lazy_images": true}, &page); err != nil {
			return nil, err
		}
		historyGen = page.History
	} else {
		if hs, ok := sw.host.Store().(durablehistory.PageStore); ok {
			if h, err := hs.ConversationHistory(ctx, machine, id); err == nil && h != nil {
				historyGen = h.History
			}
		}
		if !known {
			launcher := sw.platform.Settings(ctx).Launcher
			agent := sw.models.Models().LauncherAgent(ctx, machine, launcher)
			if models.AssistantKind(agent) != "" {
				sourceEngine = proto.AssistantExecutionIdentity(agent, "", "", launcher)
			}
		}
	}
	if historyGen == "" {
		return nil, sw.host.Refusal(ctx, "missing_generation")
	}
	if sourceEngine == "" {
		return nil, sw.host.Refusal(ctx, "unknown_engine")
	}
	if known && !row.LogicalPlaceholder && sw.spaces.IsAssistantRow(row) {
		sw.spaces.NoteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: spacework.RunSpace(row)}})
	}
	if err := st.AdoptConversationAliases(ctx, machine, id, randomHex(16), sourceEngine, sourceLauncher, historyGen, sw.devices.PhysicalAliases(machine)); err != nil {
		return nil, err
	}
	return st.LogicalConversation(ctx, machine, id)
}

// Keep room in the eight-connection pool for foreground traffic and node callbacks.

// The loop is independent of the switch-enable setting: disabling new switches
// must not strand existing routing, queued messages or deferred closures.
func (sw *Component) LogicalSweep(ctx context.Context) {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	st, ok := sw.host.Store().(LogicalSwitchStore)
	if !ok {
		return
	}
	rows, err := convswitch.SweepRows(ctx, st)
	if err != nil {
		return
	}
	candidates, err := st.ConversationPreparedCandidates(ctx)
	if err != nil {
		return
	}
	for _, candidate := range candidates {
		c, err := st.LogicalConversation(ctx, candidate.LogicalMachine, candidate.LogicalSession)
		if err != nil {
			continue
		}
		adopted := false
		if c != nil {
			for _, seg := range c.Segments {
				if seg.MachineID == candidate.MachineID && seg.SessionID == candidate.SessionID {
					adopted = true
					break
				}
			}
		}
		if adopted {
			_ = st.ConversationPreparedCandidateDone(ctx, candidate.MachineID, candidate.SessionID)
			continue
		}
		if c != nil && c.Switch != nil && c.Switch.OperationID == candidate.OperationID {
			continue
		}
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = sw.devices.PhysicalCall(closeCtx, PhysicalSwitch, 0, nil, candidate.MachineID, "session.close", map[string]any{"session_id": candidate.SessionID})
		cancel()
		if err == nil {
			_ = st.ConversationPreparedCandidateDone(ctx, candidate.MachineID, candidate.SessionID)
		}
	}
	// One read says which conversations have undelivered input, not an EXISTS for each of them (#22290). When it fails
	// none is advanced this sweep, as when every one of those reads failed.
	var pending map[[2]string]bool
	if len(rows) > 0 {
		if pending, err = st.ConversationsWithPendingInput(ctx); err != nil {
			rows = nil
		}
	}
	lh := sw
	after := lh.SweepResumeKey()
	// Resume after the last admitted conversation so repeatedly failing switches
	// in the first rows cannot keep later conversations from getting a turn.
	start := slices.IndexFunc(rows, func(c db.LogicalConversation) bool {
		return c.MachineID == after[0] && c.SessionID == after[1]
	}) + 1
	for i := range rows {
		c := rows[(start+i)%len(rows)]
		key := [2]string{c.MachineID, c.SessionID}
		if !convswitch.NeedsSweep(c, pending[key]) {
			continue
		}
		capReached, busy := lh.BeginSweep(key, logicalSweepAdvanceLimit)
		if capReached {
			break
		}
		if busy {
			continue
		}
		go func(c db.LogicalConversation) {
			defer lh.EndSweep(key)
			run, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			if ClearIntent(c.Switch) == nil && sw.ExpireLogicalSwitch(run, st, &c, time.Now()) {
				next, err := st.LogicalConversation(run, c.MachineID, c.SessionID)
				if err != nil || next == nil || next.Switch != nil {
					return
				}
				c = *next
			}
			if err := sw.AdvanceLogicalConversation(run, st, &c); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, db.ErrConversationEpoch) {
				sw.host.Logf("assistant: segment operation awaits reconciliation: %v", err)
				if op := c.Switch; op != nil {
					_ = st.NoteConversationSwitchError(ctx, c.MachineID, c.SessionID, op.OperationID, logicalSwitchErrorText(err))
				}
			}
		}(c)
	}
	closures, err := st.ConversationClosures(ctx)
	if err != nil {
		return
	}
	for _, key := range closures {
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = sw.devices.PhysicalCall(closeCtx, PhysicalSwitch, 0, nil, key[0], "session.close", map[string]any{"session_id": key[1]})
		cancel()
		if err == nil {
			_ = st.ConversationClosureDone(ctx, key[0], key[1])
		}
	}
}

// SwitchPrepareLimit bounds a switch that has not activated its target yet: past it, counted from the
// switch's start (conversation_switches.created_at, so kept across retries and restarts), the switch is rejected,
// its conversation goes back to its source and takes messages again (#15317), and the main conversation is told
// (logicalSwitchExpiredNotice). A healthy preparation takes seconds and its summary is bounded by
// SummaryTimeout; thirty minutes, the earlier limit, let a stuck switch keep a conversation unreachable with
// nobody told. A variable so tests can shorten it.

func logicalSwitchErrorText(err error) string { return segmentrotate.SwitchErrorText(err) }

// LogicalSourceMayBeRetired: c's active segment may carry the node's retirement mark, which a send must lift first.
// An activation retires its source before switching, so any switched conversation may; so may one whose prepared
// switch was cancelled after that retirement (its abandoned target is a second segment at the first epoch).

func LogicalSourceMayBeRetired(c *db.LogicalConversation) bool {
	return c.Epoch > 1 || len(c.Segments) > 1
}

// ExpireLogicalSwitch rejects c's switch when it is still before activation (preparing, prepared, or an unconfirmed
// preparation) past SwitchPrepareLimit, so the switch ends with a reason instead of retrying for good and
// a batch item waiting on it ends refused. An activated switch, its first-turn delivery and an ambiguous input
// delivery are never timed out. It reports whether it handled this pass: a cancel that could not take the lock is
// retried on the next sweep rather than racing a new attempt.

// expireLogicalSwitch rejects c's switch when it is still before activation (preparing, prepared, or an unconfirmed
// preparation) past logicalSwitchPrepareLimit, so the switch ends with a reason instead of retrying for good and
// a batch item waiting on it ends refused. An activated switch, its first-turn delivery and an ambiguous input
// delivery are never timed out. It reports whether it handled this pass: a cancel that could not take the lock is
// retried on the next sweep rather than racing a new attempt.
func (sw *Component) ExpireLogicalSwitch(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, now time.Time) bool {
	op := c.Switch
	if op == nil || op.ExpectedEpoch != c.Epoch || op.CreatedAt.IsZero() || now.Sub(op.CreatedAt) < SwitchPrepareLimit {
		return false
	}
	if op.Phase != "preparing" && op.Phase != "prepared" && op.Phase != "in_doubt" {
		return false
	}
	reason := convswitch.ExpiredReason(op, SwitchPrepareLimit)
	cancelled, err := st.CancelConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID, op.ExpectedEpoch, reason)
	if err != nil {
		sw.host.Logf("assistant: switch %s past its limit: cancel: %v", op.OperationID, err)
		return true
	}
	if !cancelled {
		return true
	}
	sw.host.Logf("assistant: switch %s of %s/%s ended: %s", op.OperationID, c.MachineID, textfmt.Short(c.SessionID), reason)
	sw.delivery.FollowHandoffEnded(c, op, reason)
	sw.AfterLogicalSwitchCancel(ctx, st, c.MachineID, c.SessionID)
	if ClearIntent(op) != nil {
		sw.ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	} else {
		sw.logicalSwitchExpiredNotice(ctx, c, op)
	}
	sw.LogicalChanged()
	sw.historyFeed.PublishSoon()
	sw.historyFeed.HistoryWake() // messages queued during the switch go to the source now
	return true
}

func (sw *Component) LogicalSwitchNoticeContext(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch) (title, target, source string, targets []string) {
	var p convswitch.LogicalSwitchRequest
	if clear := ClearIntent(op); clear != nil {
		p = clear.Target
	} else {
		_ = json.Unmarshal(op.Request, &p)
	}
	l := sw.host.Lang(ctx)
	if row, ok := sw.host.Session(ctx, c.MachineID, c.SessionID); ok {
		title = strings.TrimSpace(row.Title)
	}
	if title == "" {
		names, titles := sw.spaces.DirectionNames(ctx)
		title = cmp.Or(strings.TrimSpace(names[c.SessionID]), strings.TrimSpace(titles[c.SessionID]), i18n.T(l, "assistant-conversation_segments.switch_expired_untitled"))
	}
	for _, seg := range c.Segments {
		if seg.ID == op.SourceSegment {
			source = seg.Launcher
			break
		}
	}
	if source == "" {
		if a, ok := c.Active(); ok {
			source = a.Launcher
		}
	}
	if main := sw.platform.Settings(ctx).Main; main != "" {
		targets = append(targets, main)
	}
	if !slices.Contains(targets, c.SessionID) {
		targets = append(targets, c.SessionID)
	}
	return title, cmp.Or(p.Launcher, "?"), cmp.Or(source, "?"), targets
}

// logicalSwitchExpiredNotice tells the owner that c's switch ran out of time and was rolled back: in the main
// conversation, so a conversation that could not take messages is never left unnoticed, and in c itself when that
// is another conversation. Each notice is written once per operation, however often the sweep comes back.

func (sw *Component) logicalSwitchExpiredNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch) {
	l := sw.host.Lang(ctx)
	title, target, source, targets := sw.LogicalSwitchNoticeContext(ctx, c, op)
	text := i18n.T(l, "assistant-conversation_segments.switch_expired_notice", i18n.Args{
		"title": title, "target": target, "source": source, "limit": SwitchPrepareLimit.Round(time.Second).String()})
	for _, conversation := range targets {
		id := "switch-expired-" + op.OperationID + "-" + conversation
		if _, err := sw.historyFeed.AppendFeedOnce(ctx, id, conversation, assistantwire.FeedNotice, "", assistantwire.FeedNoticeBody{Text: text}); err != nil {
			sw.host.Logf("assistant: switch %s past its limit: notice in %s: %v", op.OperationID, textfmt.Short(conversation), err)
		}
	}
}

// LogicalSwitchRejectedNotice tells the owner that c's switch was deterministically rejected (for example,
// preparation refused/unavailable or first-turn delivery refused) and stayed on its source launcher: in the main
// conversation and in c itself when that is another conversation.

// logicalSwitchRejectedNotice tells the owner that c's switch was deterministically rejected (for example,
// preparation refused/unavailable or first-turn delivery refused) and stayed on its source launcher: in the main
// conversation and in c itself when that is another conversation.
func (sw *Component) LogicalSwitchRejectedNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	if c == nil || op == nil || ClearIntent(op) != nil {
		return
	}
	title, target, source, targets := sw.LogicalSwitchNoticeContext(ctx, c, op)
	text := convswitch.RejectedNoticeText(sw.host.Lang(ctx), title, target, source, reason, op.Error)
	key := convswitch.RejectionNoticeKey(c, op, reason)
	for _, conversation := range targets {
		id := "switch-rejected-" + key + "-" + conversation
		if _, err := sw.historyFeed.AppendFeedOnce(ctx, id, conversation, assistantwire.FeedNotice, "", assistantwire.FeedNoticeBody{Text: text}); err != nil {
			sw.host.Logf("assistant: switch %s rejected: notice in %s: %v", op.OperationID, textfmt.Short(conversation), err)
		}
	}
}

func (sw *Component) rejectLogicalSwitchPreparation(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, op *db.ConversationSwitch, clear *DirectionClearIntent, storedReason string, cause error, unclaimedOnly ...bool) error {
	if err := convswitch.RejectPreparation(ctx, st, c.MachineID, c.SessionID, op.OperationID, storedReason, len(unclaimedOnly) > 0 && unclaimedOnly[0]); err != nil {
		return err
	}
	if clear != nil {
		sw.ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	} else {
		detail := convswitch.RejectionDetail(storedReason, cause)
		sw.LogicalSwitchRejectedNotice(ctx, c, op, detail)
		sw.delivery.FollowHandoffEnded(c, op, detail)
	}
	sw.LogicalChanged()
	sw.historyFeed.PublishSoon()
	sw.historyFeed.HistoryWake()
	return nil
}

// AfterLogicalSwitchCancel rebinds a conversation whose switch was cancelled before activation: it stops following
// an abandoned target and lifts a retirement its source may already carry.

// afterLogicalSwitchCancel rebinds a conversation whose switch was cancelled before activation: it stops following
// an abandoned target and lifts a retirement its source may already carry.
func (sw *Component) AfterLogicalSwitchCancel(ctx context.Context, st LogicalSwitchStore, machine, id string) {
	if next, err := st.LogicalConversation(ctx, machine, id); err == nil && next != nil {
		rebind, cancel := context.WithTimeout(ctx, 5*time.Second)
		sw.restoreLogicalSource(rebind, next, 3)
		sw.LogicalRebind(rebind, next)
		cancel()
	}
	sw.LogicalChanged()
	sw.historyFeed.HistoryWake()
}

// RestoreAfterCancelledRetire runs where a prepared switch's own retire of its source has returned but the switch
// did not activate. If the switch was cancelled meanwhile (its source still active), it lifts the retirement again:
// the cancel's own restore can run before that retire lands on the node, or meet the node busy with it, and nothing
// else lifts the mark at the first epoch until the next send.

// restoreAfterCancelledRetire runs where a prepared switch's own retire of its source has returned but the switch
// did not activate. If the switch was cancelled meanwhile (its source still active), it lifts the retirement again:
// the cancel's own restore can run before that retire lands on the node, or meet the node busy with it, and nothing
// else lifts the mark at the first epoch until the next send.
func (sw *Component) RestoreAfterCancelledRetire(ctx context.Context, st LogicalSwitchStore, machine, id, operation string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	op, err := st.ConversationSwitch(ctx, machine, id, operation)
	if err != nil || op == nil || op.Phase != "rejected" {
		return
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	if err != nil || c == nil {
		return
	}
	if a, ok := c.Active(); !ok || a.ID != op.SourceSegment {
		return
	}
	sw.restoreLogicalSource(ctx, c, 5)
	sw.LogicalRebind(ctx, c)
}

// restoreLogicalSource lifts the node's retirement mark from c's active segment, trying up to attempts times: the
// node refuses it while another call on that conversation holds its lock.

func (sw *Component) restoreLogicalSource(ctx context.Context, c *db.LogicalConversation, attempts int) {
	a, ok := c.Active()
	if !ok || !LogicalSourceMayBeRetired(c) {
		return
	}
	var err error
	for try := range attempts {
		if try > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		if _, err = sw.devices.PhysicalCall(ctx, PhysicalSwitch, c.Epoch, nil, a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID}); err == nil {
			return
		}
	}
	sw.host.Logf("assistant: %s/%s keeps its retirement until its next send: %v", c.MachineID, textfmt.Short(c.SessionID), err)
}

// sealLogicalSource tells the node of a segment an activation retired that the conversation moved on to epoch: from
// then on it refuses a restore or a send from an earlier epoch (its MinSegmentEpoch), such as one a manager paused
// past its lease's TTL sends late. Best effort: a node from before treats it as the retire it already applied, and
// an unreachable node keeps the retirement mark, which refuses sends anyway.

func (sw *Component) sealLogicalSource(ctx context.Context, source logwire.Segment, epoch int64) {
	sealCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, _ = sw.devices.PhysicalCall(sealCtx, PhysicalSwitch, epoch, nil, source.MachineID, "assistant.segment.retire", map[string]any{"session_id": source.SessionID, "superseded_at_epoch": epoch})
}

func (sw *Component) AdvanceLogicalConversation(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation) error {
	if ClearIntent(c.Switch) != nil {
		return sw.AdvanceDirectionClear(ctx, st, c, c.Switch.OperationID)
	}
	return sw.AdvanceLogicalSwitch(ctx, st, c, nil)
}

func (sw *Component) AdvanceLogicalSwitch(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, clear *DirectionClearIntent) error {
	unresolved, unresolvedErr := st.ConversationUnresolvedInput(ctx, c.MachineID, c.SessionID)
	if unresolvedErr != nil {
		return unresolvedErr
	}
	// A pre-upgrade switch may already be preparing with a source delivery in
	// doubt. Coordinate that input before preparation/activation can block drain.
	if unresolved != nil {
		if active, ok := c.Active(); ok {
			return sw.ReconcileLogicalInput(ctx, st, c, active, *unresolved)
		}
		return nil
	}
	for _, seg := range c.Segments {
		if seg.ClosePending {
			closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := sw.devices.PhysicalCall(closeCtx, PhysicalSwitch, 0, nil, seg.MachineID, "session.close", map[string]any{"session_id": seg.SessionID})
			cancel()
			if err == nil {
				_ = st.ConversationSegmentClosed(ctx, seg.ID)
			}
		}
	}
	op := c.Switch
	var p convswitch.LogicalSwitchRequest
	if op != nil && c.Epoch == op.ExpectedEpoch {
		if clear != nil {
			p = clear.Target
		} else if err := json.Unmarshal(op.Request, &p); err != nil {
			return err
		}
	}
	if op != nil && (op.Phase == "preparing" || op.Phase == "in_doubt" && c.Epoch == op.ExpectedEpoch) {
		if p.PermissionMode == "" {
			source, _ := sw.host.Session(ctx, c.MachineID, c.SessionID)
			p.PermissionMode = cmp.Or(source.PermissionMode, "default")
		}
		handoff, claimed, err := st.ConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID)
		if err != nil {
			return err
		}
		expire := func() bool { return sw.ExpireLogicalSwitch(ctx, st, c, time.Now()) }
		rejectUnhealthy := func(cause error, unclaimed bool) error {
			return sw.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "target unhealthy", cause, unclaimed)
		}
		if clear == nil && !claimed && p.MachineID != "" && p.Launcher != "" {
			nextHandoff, nowClaimed, done, gateErr := convswitch.PrepareHealthBeforeHandoff(ctx, st, sw.models.Models(), c, op, p.MachineID, p.Launcher, SwitchPrepareLimit, expire, rejectUnhealthy)
			if done || gateErr != nil {
				return gateErr
			}
			if nowClaimed {
				handoff, claimed = nextHandoff, true
			}
		}
		if clear != nil && len(handoff) == 0 {
			if err := sw.PrepareDirectionClear(ctx, st, c, clear); err != nil {
				return err
			}
			current, err := st.ConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID)
			if err != nil || current == nil || current.Phase == "rejected" {
				return err
			}
		} else if len(handoff) == 0 && p.Carry == assistantwire.SegmentCarryNone {
			// Keep the visible segment history, but never forward even a pending zero-turn handoff.
			if err = st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, op.OperationID, json.RawMessage(DirectionClearHandoff)); err != nil {
				return err
			}
		} else if len(handoff) == 0 {
			// Resolve once for both forwarding and creation. The original carry still controls explicit rotation.
			carry := p.Carry
			if carry == assistantwire.SegmentCarryUnset && sw.platform.Settings(ctx).CarryByReference {
				carry = assistantwire.SegmentCarryReference
			}
			summaryTarget := sw.platform.Convswitch().SummaryTarget(ctx, c.MachineID, c.SessionID, op.OperationID)
			if source, ok := c.Active(); ok && carry != assistantwire.SegmentCarryReference && sw.IsZeroTurnPreparedSegment(ctx, c, source) {
				prev, err := st.ConversationPendingHandoff(ctx, c.MachineID, c.SessionID, source.ID)
				if err != nil && c.ClearFloorSeq != nil {
					return err
				}
				if len(prev) > 0 {
					handoff, err = segmentrotate.ForwardHandoff(prev, source.MachineID, p.MachineID)
					if err != nil {
						return err
					}
				}
			}
			if len(handoff) == 0 {
				h, err := sw.LogicalSwitchHandoff(ctx, st, c, p.MachineID, carry)
				if err != nil {
					return err
				}
				h.OpenTodos = sw.spaces.SegmentTodos(ctx, c.SessionID, c.MachineID, h.Summary)
				if sw.platform.Settings(ctx).PromptWorkGuide {
					h.WorkflowProtocols = segmentrotate.FormatWorkflowProtocols([]string{segmentrotate.DefaultWorkGuideProtocolSummary(string(sw.host.Lang(ctx)))})
				}
				handoff, err = json.Marshal(BoundLogicalHandoff(h))
				if err != nil {
					return err
				}
			}
			if err = st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, op.OperationID, handoff); err != nil {
				return err
			}
			if source, fallback := convswitch.SummaryMeta(handoff); source != "" || fallback != "" {
				sw.platform.Convswitch().RecordSummary(ctx, summaryTarget, source, fallback)
			}
		}
		method := "assistant.segment.receipt"
		instructions := make(map[string]any)
		// notes: the preparation's move of a leader's notes block (direction_notes.go, #31715). The target is a new
		// process, so its policy takes the direction's notes as a send that finds the leader idle would, not the block
		// the source was last given; the first input keeps that policy (ApplyPreparedLeadPolicy). The move counts once
		// the node has the prepared policy or may have it, and is put back when the preparation never went.
		var notes *directionowner.NotesCarry
		defer func() { sw.spaces.Directions().SettleNotes(ctx, notes, false) }()
		if !claimed {
			pctx := ctx
			var carry *directionowner.NotesCarry
			leader := sw.supervision.SupervisionRoleOf(ctx, c.SessionID).IsLeader()
			if leader {
				pctx, carry = directionowner.WithNotesCarry(ctx, "")
			}
			policyErr := sw.delivery.PutSupervisionInstructions(pctx, c.MachineID, c.SessionID, instructions)
			var preparedPolicy string
			if leader {
				preparedPolicy, _ = instructions["supervision_instructions"].(string)
			}
			var won bool
			won, err = st.ClaimConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, preparedPolicy)
			if err == nil && won && policyErr == nil {
				notes = carry
			} else {
				sw.spaces.Directions().SettleNotes(ctx, carry, false)
			}
			if err != nil {
				return err
			}
			if won {
				if policyErr != nil {
					_ = sw.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation unavailable", policyErr)
					return policyErr
				}
				method = "assistant.segment.prepare"
			}
		}
		params := map[string]any{"operation_id": logicalNodeOperation(c, op.OperationID), "launcher": p.Launcher, "model": p.Model, "effort": p.Effort, "permission_mode": p.PermissionMode}
		sw.WithSwitchExec(ctx, params, p)
		if err := sw.models.FingerprintSegmentTurn(ctx, params); err != nil {
			sw.host.Logf("[%s] %s: prepared segment's model: %v", c.MachineID, textfmt.Short(c.SessionID), err)
		}
		if method == "assistant.segment.prepare" {
			row, _ := sw.host.Session(ctx, c.MachineID, c.SessionID)
			params["title"] = row.Title
			params["origin"], params["origin_known"] = sw.spaces.ManagerOriginDecision(ctx, c.MachineID, c.SessionID, "", false)
			maps.Copy(params, instructions)
			sw.PutSegmentProcessPolicies(ctx, c, params, clear != nil || p.Carry == assistantwire.SegmentCarryNone)
			if p.ConfigDir != "" {
				params["config_dir"] = p.ConfigDir
			}
			if seat, _ := sw.supervision.ActiveSupervisor(ctx, c.SessionID); seat.IsSpace() {
				row.Space = seat.Space
			}
			cwd, _, err := sw.spaces.PrepareSpaceOnce(ctx, p.MachineID, row.Space, false, p.Carry.Valid())
			if errors.Is(err, sw.platform.SegmentSkillsMissingError()) {
				// The node requested the missing files. Fetch them before the new process discovers skills.
				cwd, _, err = sw.spaces.PrepareSpaceOnce(ctx, p.MachineID, row.Space, false, true)
			}
			if err != nil {
				_ = sw.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation unavailable", err)
				return err
			}
			params["cwd"] = cwd
		}
		// The durable claim allows one start. A saved positive receipt survives
		// manager and node restarts. The node prepares an empty, private session
		// and may call back into the hub, so release the DB connection before the RPC.
		targetSession, err := st.ConversationPreparedSession(ctx, c.MachineID, c.SessionID, op.OperationID, p.MachineID, c.Epoch)
		if err != nil {
			return err
		}
		if targetSession == "" {
			if p.AllowOfflineSource && method == "assistant.segment.prepare" && !sw.spaces.MachineFallbackReady(ctx, c, p) {
				return sw.spaces.CancelMachineFallback(ctx, st, c)
			}
			callCtx, cancelCall := ctx, func() {}
			if clear == nil && method == "assistant.segment.prepare" {
				var done bool
				var gateErr error
				if callCtx, cancelCall, done, gateErr = convswitch.PrepareHealthBeforeRPC(ctx, sw.models.Models(), op, p.MachineID, p.Launcher, SwitchPrepareLimit, expire, rejectUnhealthy); done || gateErr != nil {
					return gateErr
				}
			}
			raw, err := sw.devices.PhysicalCall(callCtx, PhysicalSwitch, c.Epoch, nil, p.MachineID, method, params)
			cancelCall()
			// A failed receipt lookup leaves the earlier prepare unconfirmed. Only
			// a definite failure of the initial prepare can reject it here.
			if err != nil && method == "assistant.segment.prepare" && LogicalNotTaken(err) {
				if p.MachineFallback != nil {
					sw.models.Models().NoteAssistantSignInRefusal(ctx, p.MachineID, p.Launcher, params, sw.supervision.BusError(err))
				}
				reason, refusal := "preparation refused", (*rpc.Error)(nil)
				if clear != nil && errors.As(sw.supervision.BusError(err), &refusal) && refusal.Code == proto.TurnErrorNotLoggedIn {
					reason = ClearNotLoggedIn // a Clear keeps the node's reason for its receipt (directionClearReceipt)
				}
				return sw.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, reason, err)
			}
			sw.spaces.Directions().SettleNotes(ctx, notes, true) // the node runs the prepared policy, or may (in doubt)
			notes = nil
			if err != nil {
				_ = st.ResolveConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, "in_doubt", "preparation receipt pending")
				return err
			}
			var reply struct {
				SessionID string `json:"session_id"`
				Prepared  bool   `json:"prepared"`
			}
			if json.Unmarshal(raw, &reply) != nil || !reply.Prepared || reply.SessionID == "" {
				return nil
			}
			targetSession = reply.SessionID
			// Keep the positive receipt even if cancellation or deletion won during the
			// RPC. Mapping checks authority again, and the sweep closes an orphan.
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = st.RecordConversationPreparedCandidate(save, db.ConversationPreparedCandidate{
				MachineID: p.MachineID, SessionID: targetSession,
				LogicalMachine: c.MachineID, LogicalSession: c.SessionID, OperationID: op.OperationID,
			})
			cancel()
			if err != nil {
				return err
			}
		}
		source, ok := c.Active()
		if !ok {
			return sw.host.Refusal(ctx, "unavailable")
		}
		target, err := sw.models.LogicalTarget(ctx, p.MachineID, p.Launcher, "")
		if p.AllowOfflineSource && (err != nil || !target.SupervisionPolicy || !sw.spaces.MachineFallbackValid(ctx, c.MachineID, c.SessionID, c, p)) {
			return sw.spaces.CancelMachineFallback(ctx, st, c)
		}
		if err != nil {
			return err
		}
		// Record a provisional bound for preparation. A clear measures the final end after retirement.
		var tailSeq int
		if p.AllowOfflineSource {
			tailSeq = p.MachineFallback.TailSeq
		} else if tailSeq, err = sw.LogicalSwitchTail(ctx, c, source); err != nil {
			return err
		}
		var prepared logwire.Segment
		prepared.ID = randomHex(16)
		prepared.MachineID = p.MachineID
		prepared.SessionID = targetSession
		prepared.Engine = target.Engine
		prepared.Launcher = p.Launcher
		prepared.Model = p.Model
		prepared.Effort = p.Effort
		if p.FollowsDefault {
			prepared.Model, prepared.Effort = "", "" // it follows the defaults, with no model of its own (follow_handoff.go)
		}
		prepared.PermissionMode = p.PermissionMode
		if err = st.PrepareConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, prepared, db.SegmentRoute{Runtime: p.Runtime, Channel: p.Channel}, tailSeq); err != nil {
			return err
		}
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil || c == nil || c.Switch == nil || c.Switch.OperationID != op.OperationID {
			return err
		}
		op = c.Switch
	}
	if op != nil && op.Phase == "prepared" {
		// Card creation/approval is fenced by this durable unfinished operation. Check the authoritative pending
		// inventory across both the logical root and active physical segment (including machine aliases).
		physMachine, physSession := c.MachineID, c.SessionID
		if source, ok := c.Active(); ok {
			physMachine, physSession = source.MachineID, source.SessionID
		}
		if sw.ClearHasInteraction(c.MachineID, c.SessionID, physMachine, physSession) {
			if clear != nil {
				return sw.RejectDirectionClear(ctx, st, c, ClearInteractionPending)
			}
			return sw.host.Refusal(ctx, "busy")
		}
		if source, ok := c.Active(); ok {
			_, err := sw.devices.PhysicalCall(ctx, PhysicalSwitch, c.Epoch, nil, source.MachineID, "assistant.segment.retire", map[string]any{"session_id": source.SessionID, "operation_id": op.OperationID})
			if err != nil && (clear != nil || !errors.Is(err, apierr.ErrOffline) && !errors.Is(sw.supervision.BusError(err), apierr.ErrOffline) && !errors.Is(sw.supervision.BusError(err), rpc.ErrClosed)) {
				if clear != nil && LogicalNotTaken(err) {
					code := assistantwire.CodeConversationBusy
					if sw.ClearHasInteraction(c.MachineID, c.SessionID, source.MachineID, source.SessionID) {
						code = ClearInteractionPending
					}
					return sw.RejectDirectionClear(ctx, st, c, code)
				}
				// The retire may still have landed on the node.
				sw.RestoreAfterCancelledRetire(ctx, st, c.MachineID, c.SessionID, op.OperationID)
				return err
			}
		}
		if p.AllowOfflineSource && !sw.spaces.MachineFallbackReady(ctx, c, p) {
			return sw.spaces.CancelMachineFallback(ctx, st, c)
		}
		var activationErr error
		if clear == nil {
			activationErr = st.ActivateConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, c.Epoch)
		} else {
			activationErr = sw.ActivateDirectionClear(ctx, st, c)
		}
		if activationErr != nil {
			if errors.Is(activationErr, db.ErrConversationEpoch) {
				sw.RestoreAfterCancelledRetire(ctx, st, c.MachineID, c.SessionID, op.OperationID)
			}
			return activationErr
		}
		if p.Carry.Valid() {
			// Standing memory is pinned by public identity, which survives the rotation.
			sw.spaces.ResetStanding(c.MachineID, c.SessionID)
		}
		if isMainSession(sw.platform.Settings(ctx), c.MachineID, c.SessionID) {
			sw.spaces.RetireOpenPlans(ctx, c.SessionID)
		}
		sw.spaces.ResumeSetupRelays(ctx, "", c.SessionID) // what waited there for another launcher goes in
		retiredEpoch := c.Epoch
		source, hadSource := c.Active()
		var err error
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return err
		}
		if hadSource && c != nil {
			sw.sealLogicalSource(ctx, source, retiredEpoch+1)
		}
		sw.LogicalRebind(ctx, c)
		if clear != nil && c != nil {
			defer sw.ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
			sw.ClearSignedOutNotice(ctx, c, op.OperationID, clear)
		}
		if c != nil && sw.host.Supervises(ctx, c.SessionID) {
			sw.spaces.SyncAgyIdleCompactionToNodes(ctx)
		}
	}
	if c == nil {
		return nil
	}
	if c.Switch == nil {
		if active, ok := c.Active(); ok && sw.IsVanishedZeroTurnSegment(ctx, c, active) {
			if pending, err := st.ConversationInputPending(ctx, c.MachineID, c.SessionID); err == nil && pending {
				if _, err := sw.BeginZeroTurnRecoverySwitch(ctx, st, c, active); err != nil {
					return err
				}
				sw.historyFeed.HistoryWake()
				return nil
			}
		}
	}
	return sw.DrainLogicalInput(ctx, st, c)
}

// LogicalSwitchTail asks for a proven physical end. A reserved empty session can lack a transcript.

// logicalSwitchTail asks for a proven physical end. A reserved empty session can lack a transcript.
func (sw *Component) LogicalSwitchTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment) (int, error) {
	var tail durablehistory.Page
	var tailSeq int
	err := sw.PhysicalCall(ctx, source.MachineID, assistantwire.DeviceSessionItems, map[string]any{"session_id": source.SessionID, "limit": 1, "lazy_images": true}, &tail)
	if err == nil && tail.ToSeq != nil && !tail.MoreAfter {
		tailSeq = *tail.ToSeq
	} else if sw.IsZeroTurnEmptyTail(ctx, c, source, tail, err) {
		tailSeq = 0
	} else if err != nil {
		return 0, err
	} else {
		return 0, sw.host.Refusal(ctx, "missing_generation")
	}
	return tailSeq, nil
}

func (sw *Component) IsZeroTurnEmptyTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment, tail durablehistory.Page, err error) bool {
	emptyPage := err == nil && (tail.ToSeq == nil || *tail.ToSeq == 0) && len(tail.Items) == 0
	missingTranscript := err != nil && IsMissingTranscriptErr(err)
	return (emptyPage || missingTranscript) && sw.IsZeroTurnPreparedSegment(ctx, c, source)
}

func (sw *Component) BeginZeroTurnRecoverySwitch(ctx context.Context, st LogicalConversationStore, c *db.LogicalConversation, active logwire.Segment, wrote ...*bool) (*db.LogicalConversation, error) {
	launcher := active.Launcher
	if launcher == "" {
		launcher = proto.AssistantEngineKind(active.Engine)
	}
	if active.MachineID == "" || launcher == "" {
		return nil, sw.host.Refusal(ctx, "unavailable")
	}
	target, err := sw.models.LogicalTarget(ctx, active.MachineID, launcher, "")
	if err != nil {
		return nil, err
	}
	role, err := sw.LogicalRoleRequired(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	if role && !target.SupervisionPolicy {
		return nil, sw.supervision.SupervisionRuntimeRefusal(ctx, active.MachineID)
	}
	configDir, err := sw.models.Models().SwitchConfigDir(ctx, target.Engine, "")
	if err != nil {
		return nil, err
	}
	p := convswitch.LogicalSwitchRequest{
		OperationID:    "zero-turn-recover-" + randomHex(12),
		ExpectedEpoch:  c.Epoch,
		MachineID:      active.MachineID,
		Launcher:       launcher,
		Model:          active.Model,
		Effort:         active.Effort,
		PermissionMode: active.PermissionMode,
		ConfigDir:      configDir,
	}
	request, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	beginErr := st.BeginConversationSwitch(ctx, c.MachineID, c.SessionID, db.ConversationSwitch{
		OperationID: p.OperationID, ExpectedEpoch: c.Epoch, SourceSegment: active.ID, Request: request,
	})
	if beginErr != nil && !errors.Is(beginErr, db.ErrConversationSwitchBusy) && !errors.Is(beginErr, db.ErrConversationEpoch) {
		if len(wrote) > 0 && wrote[0] != nil {
			*wrote[0] = true
		}
		return nil, beginErr
	}
	if beginErr == nil && len(wrote) > 0 && wrote[0] != nil {
		*wrote[0] = true
	}
	sw.LogicalChanged()
	next, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	if next == nil || next.Deleted {
		return nil, db.ErrConversationDeleted
	}
	return next, nil
}

func (sw *Component) DrainLogicalInput(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation) (retErr error) {
	a, ok := c.Active()
	if !ok {
		return nil
	}
	unresolved, err := st.ConversationUnresolvedInput(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return err
	}
	if unresolved != nil {
		return sw.ReconcileLogicalInput(ctx, st, c, a, *unresolved)
	}
	if c.Switch != nil && c.Switch.Phase != "active" {
		return nil
	}
	pending, err := st.ConversationInputPending(ctx, c.MachineID, c.SessionID)
	if err != nil || !pending {
		return err
	}
	vanishedActiveTarget := c.Switch != nil && c.Switch.Phase == "active" && sw.IsVanishedZeroTurnSegment(ctx, c, a)
	delivery, ok := st.(LogicalDeliveryStore)
	if !ok {
		return sw.host.Refusal(ctx, "unavailable")
	}
	input, err := st.ClaimConversationInput(ctx, c.MachineID, c.SessionID, c.Epoch)
	if err != nil || input == nil {
		return err
	}
	defer sw.historyFeed.PublishSoon() // its row's undelivered bubble moves on: awaiting its receipt, then gone or expired
	// Until the input call is attempted, local validation/restore failures prove
	// no message was sent. Do not strand that input as an ambiguous crash claim.
	dispatched := false
	defer func() {
		if retErr == nil || dispatched {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		operation := ""
		if c.Switch != nil {
			operation = c.Switch.OperationID
		}
		if err := delivery.RequeueClaimedConversationInput(cleanup, c.MachineID, c.SessionID, c.Epoch, *input, operation); err != nil {
			retErr = errors.Join(retErr, err)
			return
		}
		if c.Switch != nil {
			if next, err := st.LogicalConversation(cleanup, c.MachineID, c.SessionID); err == nil {
				sw.LogicalRebind(cleanup, next)
			}
		}
		sw.historyFeed.HistoryWake()
	}()
	var queued queuedSwitchInput
	if err = json.Unmarshal(input.Payload, &queued); err != nil {
		return err
	}
	ctx = queued.Memory.Restore(ctx, queued.Params, memoryapp.TodoStateLookup(sw.host.Store(), sw.host.Location))
	if queued.Transport != nil {
		ctx = context.WithValue(ctx, LogicalTransportKey{}, *queued.Transport)
	}
	if queued.Method == assistantwire.DeviceAssistantSend && len(queued.Wake) == 0 {
		ctx, err = sw.delivery.ApplyQueuedRoutedWake(ctx, c.SessionID, queued.Params)
		if err != nil {
			return err
		}
	} else if len(queued.Wake) > 0 {
		ctx, err = sw.delivery.ApplyStoredRoutedWake(ctx, queued.Wake)
		if err != nil {
			return err
		}
	}
	handoff, err := convswitch.InputHandoff(ctx, st, c, a.ID)
	if err != nil {
		return err
	}
	var h segmentHandoff
	hasHandoff := c.Switch != nil || len(handoff) > 0
	if hasHandoff {
		if err = json.Unmarshal(handoff, &h); err != nil {
			return err
		}
	}
	notesTaken := false
	pctx := ctx
	if h.PreparedSupervision == "" || !sw.supervision.SupervisionRoleOf(ctx, c.SessionID).IsLeader() {
		var carry *directionowner.NotesCarry
		pctx, carry = directionowner.WithNotesCarry(ctx, "")
		defer func() { sw.spaces.Directions().SettleNotes(ctx, carry, notesTaken) }()
	}
	if err = sw.delivery.PutSupervisionInstructions(pctx, c.MachineID, c.SessionID, queued.Params); err != nil {
		return err
	}
	if a.Ordinal > 1 {
		route := c.Route(a.ID)
		pick := models.ModelPick{Launcher: a.Launcher, Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: a.Effort}
		follows, purpose := sw.models.FollowsDefault(ctx, c.MachineID, c.SessionID)
		follows = follows && !sw.schedule.Schedule().KeepsFollowupModel(ctx, c.MachineID, c.SessionID, queued.Params)
		if sw.models.Models().QueuedSegmentSend(ctx, purpose, c.MachineID, c.SessionID, a.MachineID, pick, a.Engine, a.PermissionMode, follows, queued.Params, sw.models.SegmentEngine(ctx, a.MachineID)) {
			sw.WithSwitchExec(ctx, queued.Params, convswitch.LogicalSwitchRequest{Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: a.Effort})
			// Fingerprinted like the preparation and a direct send.
			if err := sw.models.FingerprintSegmentTurn(ctx, queued.Params); err != nil {
				sw.host.Logf("[%s] %s: queued input's segment model: %v", c.MachineID, textfmt.Short(c.SessionID), err)
			}
		}
		sw.PutSegmentProcessPolicies(ctx, c, queued.Params, h.Clear)
		// The active segment's mode is inherited state, not the queued caller's explicit choice. A Claude segment uses
		// the current default; non-Claude and external segments keep their legacy generic mode without a resume default.
		delete(queued.Params, assistantwire.PermissionModeExplicitParam)
		defaultMode, _ := queued.Params[assistantwire.DefaultPermissionModeParam].(string)
		useDefault := defaultMode != "" && !proto.IsExternalLauncher(a.Launcher) && sw.models.StartPermissionModeSupported(ctx, a.MachineID, a.Launcher, defaultMode)
		if useDefault && a.Launcher != "" && a.Launcher != "claude" {
			agent := sw.models.Models().LauncherAgent(models.WithUnhidden(ctx, a.Launcher), a.MachineID, a.Launcher)
			useDefault = agent == "" || agent == "claude"
		}
		if useDefault && a.Ordinal != c.ClearFloorOrdinal {
			delete(queued.Params, "permission_mode")
		} else {
			delete(queued.Params, assistantwire.DefaultPermissionModeParam)
		}
	}
	preparedApplied := false
	if hasHandoff {
		preparedApplied = h.ApplyPreparedLeadPolicy(queued.Params, sw.supervision.SupervisionRoleOf(ctx, c.SessionID).IsLeader())
		if !h.Clear {
			text, _ := queued.Params["text"].(string)
			queued.Params["text"] = RenderLogicalHandoff(string(sw.host.Lang(ctx)), h.mainHandoff, text)
		}
	}
	// Claim -> lease -> RPC -> settle (#18578): the input_drain lease fences activation and the input's expiry while
	// it goes, and no transaction is open during the node call.
	var sendErr error
	lease, current, err := sw.AcquireLogicalLease(ctx, st, c.MachineID, c.SessionID, c.Epoch, db.LeaseInputDrain, queued.Method, input.ClientMsgID, false)
	if err != nil {
		return err
	}
	err = func() error {
		defer lease.Release()
		active, ok := current.Active()
		if !ok || active.ID != a.ID {
			return db.ErrConversationEpoch
		}
		valid, err := delivery.ConversationInputClaimCurrent(lease.LeaseCtx(), c.MachineID, c.SessionID, c.Epoch, *input)
		if err != nil {
			return err
		}
		if !valid {
			return db.ErrConversationEpoch
		}
		if err := sw.delivery.CheckRoutedWake(lease.LeaseCtx(), queued.Method); err != nil {
			// Withdrawal is independent of the activated target's ability to receive input.
			dispatched, sendErr = true, err
			return nil
		}
		if vanishedActiveTarget && current.Switch != nil && current.Switch.Phase == "active" && sw.PhysicalSegmentMissing(lease.LeaseCtx(), active) {
			return sw.host.Refusal(ctx, "unavailable")
		}
		if LogicalSourceMayBeRetired(current) {
			if _, err := sw.devices.PhysicalCall(lease.LeaseCtx(), PhysicalLeased, lease.LeaseEpoch(), lease, a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID}); err != nil {
				return err
			}
		}
		if active.Ordinal > 1 {
			marker, ok := sw.host.Store().(LogicalSegmentInputStore)
			if !ok {
				return sw.host.Refusal(ctx, "unavailable")
			}
			if err := marker.MarkConversationSegmentDispatched(lease.LeaseCtx(), c.MachineID, c.SessionID, active.ID); err != nil {
				return err
			}
		}
		dispatched = true
		_, sendErr = sw.devices.PhysicalCall(lease.LeaseCtx(), PhysicalLeased, lease.LeaseEpoch(), lease, a.MachineID, queued.Method, CloneLogicalParams(queued.Params, a))
		if !preparedApplied && (sendErr == nil || (!errors.Is(sendErr, sw.platform.StandalonePermissionStaleError()) && !LogicalNotTaken(sendErr))) {
			notesTaken = true
		}
		return nil
	}()
	if err != nil {
		return err
	}
	outcome := "accepted"
	if sendErr != nil {
		outcome = "in_doubt"
		if errors.Is(sendErr, sw.platform.StandalonePermissionStaleError()) || LogicalNotTaken(sendErr) {
			outcome = "rejected"
		}
	}
	operation := ""
	if c.Switch != nil && !errors.Is(sendErr, sw.platform.StandalonePermissionStaleError()) {
		operation = c.Switch.OperationID
	}
	startupRefused := outcome == "rejected" && logicalStartupRefused(sendErr)
	if startupRefused {
		outcome = db.ConversationDeliveryStartupRefused
	}
	if err = delivery.ResolveClaimedConversationDelivery(ctx, c.MachineID, c.SessionID, c.Epoch, *input, operation, outcome); err != nil {
		return err
	}
	if c.Switch != nil {
		next, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return err
		}
		sw.LogicalRebind(ctx, next)
		if operation != "" && (outcome == "rejected" || startupRefused) && ClearIntent(c.Switch) == nil {
			detail := "first turn refused"
			if sendErr != nil {
				if text := strings.TrimSpace(logicalSwitchErrorText(sendErr)); text != "" {
					detail = text
				}
			}
			sw.LogicalSwitchRejectedNotice(ctx, cmp.Or(next, c), c.Switch, detail)
			sw.LogicalChanged()
		}
	}
	sw.historyFeed.HistoryWake()
	if startupRefused || outcome == "rejected" {
		sw.LogicalInputFailed(ctx, st, c.MachineID, c.SessionID, input.ClientMsgID)
	}
	if startupRefused {
		sw.host.Logf("assistant: queued input %s of %s/%s refused before startup completed", textfmt.Short(input.ClientMsgID), c.MachineID, textfmt.Short(c.SessionID))
		return nil
	}
	return sendErr
}

// logicalStartupRefused requires both a startup refusal code and explicit non-delivery.

func logicalStartupRefused(err error) bool {
	code, _ := supervisequeue.ErrorCode(err)
	return convswitch.StartupRefused(callerror.Delivered(err), code, undeliveredbg.ErrReason(err))
}

// Prepare, direct sends and queued sends share the public conversation's process
// settings. Resolve them after routing so queue identity never includes a refresh.

func (sw *Component) PutSegmentProcessPolicies(ctx context.Context, c *db.LogicalConversation, p map[string]any, clear bool) {
	main := isMainSession(sw.platform.Settings(ctx), c.MachineID, c.SessionID)
	leader := sw.supervision.SupervisionRoleOf(ctx, c.SessionID).IsLeader()
	p["is_main"] = main
	// A queued source has crossed JSON. Preserve explicit task and routine
	// attribution in either representation, but reconstruct an empty source.
	source, _ := p["model_source"].(modelhttp.Source)
	if raw, ok := p["model_source"].(map[string]any); ok {
		source.Role, _ = raw["role"].(string)
	}
	if strings.TrimSpace(source.Role) == "" {
		p["model_source"] = sw.models.ConversationModelSource(ctx, c.MachineID, c.SessionID)
	}
	sw.spaces.PutSessionProcess(ctx, leader || sw.supervision.IsBackground(ctx, c.SessionID), p)
	sw.spaces.PutCompactWindow(ctx, c.MachineID, c.SessionID, p, leader || clear || sw.spaces.CompactRole(ctx, c.MachineID, c.SessionID) != "")
	sw.spaces.PutCacheKeepalive(ctx, c.MachineID, c.SessionID, main, p)
}

// Keep the prepared lead's policy for the first input. The current manager role still controls eligibility.

// ApplyPreparedLeadPolicy applies the prepared segment policy carried in raw handoff JSON.
func ApplyPreparedLeadPolicy(raw json.RawMessage, params map[string]any, leader bool) (bool, error) {
	var handoff segmentHandoff
	if err := json.Unmarshal(raw, &handoff); err != nil {
		return false, err
	}
	return handoff.ApplyPreparedLeadPolicy(params, leader), nil
}

func (handoff segmentHandoff) ApplyPreparedLeadPolicy(params map[string]any, leader bool) bool {
	if policy, _ := params["supervision_instructions"].(string); policy != "" && handoff.PreparedSupervision != "" && leader {
		params["supervision_instructions"] = handoff.PreparedSupervision
		return true
	}
	return false
}

func RenderLogicalHandoff(language string, h mainHandoff, text string) string {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	return segmentrotate.RenderSegment(prompts.SegmentHandoff{
		Language: language, FromLauncher: h.FromLauncher, FromModel: h.FromModel,
		Previous: prompts.EngineHandoffTranscript{Engine: h.FromEngine, Session: h.NativeSessionID, Path: h.TranscriptPath},
		Older:    h.Older,
		Summary:  h.Summary, Recent: turns, OpenTodos: h.OpenTodos, WorkflowProtocols: h.WorkflowProtocols, Partial: h.Partial, HistoryMissing: h.HistoryMissing, Text: text,
	})
}

// appendTrailingToolTurns appends bounded text-only completed tool outputs from the tail of items
// so a fresh segment preserves finished work without repeating completed actions.

func appendTrailingToolTurns(h *mainHandoff, items []proto.Item) {
	tail, capped, incomplete := segmentrotate.TrailingCompletedToolTurns(items)
	h.Partial = h.Partial || capped
	h.HistoryMissing = h.HistoryMissing || incomplete
	for _, t := range tail {
		h.Recent = append(h.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{t.Role, t.Text})
	}
}

func setPreviousSession(h *mainHandoff, a logwire.Segment, target string, source mainHandoff) {
	ref := HandoffReference(a, target, source.NativeSessionID, source.TranscriptPath)
	h.FromEngine, h.NativeSessionID, h.TranscriptPath = ref.Engine, ref.Session, ref.Path
}

type handoffTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type mainHandoff struct {
	From              string                     `json:"from"`
	MachineID         string                     `json:"machine_id"`
	Until             time.Time                  `json:"until"`
	For               string                     `json:"for,omitempty"`
	FromEngine        string                     `json:"from_engine,omitempty"`
	NativeSessionID   string                     `json:"native_session_id,omitempty"`
	TranscriptPath    string                     `json:"transcript_path,omitempty"`
	FromLauncher      string                     `json:"from_launcher,omitempty"`
	FromModel         string                     `json:"from_model,omitempty"`
	Summary           string                     `json:"summary,omitempty"`
	SummarySource     proto.HandoffSummarySource `json:"summary_source,omitempty"`
	SummaryFallback   string                     `json:"summary_fallback,omitempty"`
	OpenTodos         string                     `json:"open_todos,omitempty"`
	WorkflowProtocols string                     `json:"workflow_protocols,omitempty"`
	Partial           bool                       `json:"partial,omitempty"`
	// HistoryMissing marks a genuine source read failure or incomplete stored history, as opposed to Partial's
	// routine compact-budget bounding while the full history remains reachable.
	HistoryMissing bool                              `json:"history_missing,omitempty"`
	Recent         []handoffTurn                     `json:"recent,omitempty"`
	Older          []prompts.EngineHandoffTranscript `json:"older,omitempty"`
	Pick           *models.ModelPick                 `json:"pick,omitempty"`
}

func (sw *Component) LogicalSwitchHandoff(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, target string, carry assistantwire.SegmentCarry) (mainHandoff, error) {
	var h mainHandoff
	reference := carry == assistantwire.SegmentCarryReference
	params := json.RawMessage(`{"skip_background":true}`)
	if reference {
		params = json.RawMessage(`{"skip_background":true,"reference_only":true}`)
	}
	raw, err := sw.Call(ctx, st, c, assistantwire.DeviceAssistantHandoff, params)
	if err != nil && !reference {
		// When the active source machine is offline and Postgres has no covered page yet,
		// degrade to a partial handoff carrying any persisted summary instead of blocking failover.
		if a, ok := c.Active(); ok && (errors.Is(sw.supervision.BusError(err), apierr.ErrOffline) || errors.Is(sw.supervision.BusError(err), rpc.ErrClosed) || sw.devices.MachinePhysicallyOffline(ctx, a.MachineID)) {
			setPreviousSession(&h, a, target, mainHandoff{})
			h.Older = sw.OlderReferences(ctx, c, a, "")
			h.Partial = true
			h.HistoryMissing = true
			h.SummarySource = proto.HandoffSummaryNone
			h.SummaryFallback = "source machine offline"
			if history, ok := sw.host.Store().(durablehistory.PageStore); ok {
				if source, herr := history.ConversationHistory(ctx, a.MachineID, a.SessionID); herr == nil && source != nil && source.SummaryKnown {
					h.Summary = segmentrotate.SanitizeText(source.Summary)
					if h.Summary != "" {
						h.SummarySource = proto.HandoffSummaryPersisted
					}
				}
			}
			return BoundLogicalHandoff(h), nil
		}
		return mainHandoff{}, err
	}
	if err == nil {
		err = json.Unmarshal(raw, &h)
	}
	if err != nil {
		if !reference {
			return h, err
		}
		h = mainHandoff{Partial: true, HistoryMissing: true}
	}
	row, _ := sw.host.Session(ctx, c.MachineID, c.SessionID)
	h.FromLauncher, h.FromModel = HandoffExecution(row, c, nil)
	previousSummary := segmentrotate.SanitizeText(h.Summary)
	if len(previousSummary) > segmentrotate.SummaryMaxBytes {
		previousSummary = segmentrotate.ClipSummaryUTF8Bytes(previousSummary, segmentrotate.SummaryMaxBytes)
		h.Partial = true
	}
	h.Summary = ""
	addTailTools := func() {
		if limit := EarlyHandoffTailLimit(row, c); limit > 0 {
			if tailPage, err := sw.Page(ctx, st, c, durablehistory.Params{Limit: limit, LazyImages: true}); err == nil {
				if segmentrotate.NeedsTrailingToolHandoff(row) {
					appendTrailingToolTurns(&h, tailPage.Items)
				}
				h.FromLauncher, h.FromModel = HandoffExecution(row, c, tailPage.Items)
			}
		}
	}
	if a, ok := c.Active(); ok {
		if history, ok := sw.host.Store().(durablehistory.PageStore); ok && !reference {
			source, err := history.ConversationHistory(ctx, a.MachineID, a.SessionID)
			if err != nil {
				return h, err
			}
			if source != nil && source.SummaryKnown {
				if clean := segmentrotate.SanitizeText(source.Summary); clean != "" {
					h.Summary = clean
					h.SummarySource = proto.HandoffSummaryPersisted
				}
			}
		}

		var source mainHandoff
		if err := sw.ReadHandoffSource(ctx, a, target, reference || h.Summary != "", &source); err != nil {
			source = mainHandoff{}
		}
		setPreviousSession(&h, a, target, source)
		h.Older = sw.OlderReferences(ctx, c, a, target)
		if !reference && h.Summary == "" {
			h.Summary = segmentrotate.SanitizeText(source.Summary)
			if h.Summary != "" {
				h.SummarySource = proto.HandoffSummaryRuntime
			}
		}
		if h.Summary != "" {
			addTailTools()
			return BoundLogicalHandoff(h), nil
		}
	}
	// Reference carry never reads checkpoints or waits for synthesis.
	if reference || len(h.Recent) == 0 {
		addTailTools()
		h.SummarySource = proto.HandoffSummaryNone
		return BoundLogicalHandoff(h), nil
	}
	page, err := sw.HandoffPage(ctx, st, c, durablehistory.Params{Limit: 500, LazyImages: true})
	if err != nil {
		return h, err
	}
	appendTrailingToolTurns(&h, page.Items)
	h.FromLauncher, h.FromModel = HandoffExecution(row, c, page.Items)
	summaryTurns, summaryTruncated, summaryIncomplete := segmentrotate.SummaryTurns(page.Items, 120000)
	h.Partial = h.Partial || summaryTruncated || page.Partial || (page.HasMore != nil && *page.HasMore)
	h.HistoryMissing = h.HistoryMissing || summaryIncomplete || page.Partial
	payload := map[string]any{"previous_summary": previousSummary, "history": summaryTurns}
	if h.FromLauncher != "" || h.FromModel != "" {
		payload["previous_execution"] = map[string]string{"launcher": h.FromLauncher, "model": h.FromModel}
	}
	input, _ := json.Marshal(payload)
	call, err := HandoffSummaryCall(sw.host.Hello(ctx).Locale, string(input))
	if err != nil {
		return h, err
	}
	draft := prompts.SegmentHandoff{Partial: h.Partial}
	source, fallback, err := segmentrotate.Summarize(ctx, &draft, SummaryTimeout, previousSummary, func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
		return sw.models.Models().RunModelCall(ctx, "kb", "conversation handoff", "conversation handoff", call)
	})
	if err != nil {
		return h, err
	}
	h.Summary, h.SummarySource, h.SummaryFallback, h.Partial = draft.Summary, source, fallback, draft.Partial
	if fallback != "" {
		sw.host.Logf("assistant: conversation handoff for %s/%s continues without a new summary: %s", c.MachineID, textfmt.Short(c.SessionID), fallback)
	}
	return BoundLogicalHandoff(h), nil
}

func HandoffSummaryCall(locale, input string) (models.CheckedCall, error) {
	// Keep the default output budget for providers that cannot turn thinking off.
	call, err := models.CheckModelCall(assistantwire.ModelCompleteParams{
		System:   prompts.RenderSegmentSummary(answerlang.Of(locale)),
		Messages: []assistantwire.ModelMessage{{Role: "user", Content: input}},
	})
	return call.WithoutThinking(), err
}

func BoundLogicalHandoff(h mainHandoff, keepSourcePartial ...bool) mainHandoff {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	var outRecent []prompts.HandoffTurn
	h.FromLauncher, h.FromModel, h.Summary, outRecent, h.Partial = segmentrotate.BoundHandoff(h.FromLauncher, h.FromModel, h.Summary, turns, h.Partial, keepSourcePartial...)
	h.OpenTodos = segmentrotate.BoundOpenTodos(h.OpenTodos)
	h.WorkflowProtocols = segmentrotate.BoundWorkflowProtocols(h.WorkflowProtocols)
	if len(outRecent) == 0 {
		h.Recent = nil
	} else {
		h.Recent = make([]handoffTurn, len(outRecent))
		for i, t := range outRecent {
			h.Recent[i].Role, h.Recent[i].Text = t.Role, t.Text
		}
	}
	return h
}

// SummaryTimeout bounds the one attempt a switch makes at a new handoff summary. The summary is a nicety: a
// switch never waits on the knowledge-processing model past it, while giving large histories enough room to finish.
// A variable so tests can shorten it.

func (sw *Component) specSwitchRequest(ctx context.Context, p convswitch.LogicalSwitchRequest) (convswitch.LogicalSwitchRequest, error) {
	launcher, spec, err := sw.models.Models().ProjectSwitchSpec(ctx, p.MachineID, p.Launcher, proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort})
	if err != nil {
		return p, &rpc.Error{Code: assistantwire.CodeBadRequest, Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort = launcher, spec.Runtime, spec.Channel, spec.Model, spec.Effort
	return p, nil
}

func (sw *Component) WithSwitchExec(ctx context.Context, params map[string]any, p convswitch.LogicalSwitchRequest) {
	p.ApplyExecution(sw.models.Models().ExecDecl(ctx), params)
}

type segmentHandoff struct {
	mainHandoff
	Clear               bool   `json:"clear,omitempty"`
	PreparedSupervision string `json:"prepared_supervision,omitempty"`
}

type queuedSwitchInput struct {
	Method    string                    `json:"method"`
	Params    map[string]any            `json:"params"`
	Memory    *memoryapp.QueuedDispatch `json:"memory,omitempty"`
	Transport *devicewire.NodeCall      `json:"transport,omitempty"`
	Wake      json.RawMessage           `json:"card_wake,omitempty"`
}

type LogicalPickStore interface {
	LogicalConversationStore
	SetConversationPick(context.Context, string, string, int64, db.ConversationPick) error
}

// MarshalBoundedHandoff bounds summary and recent turns under the handoff budget and returns the wire JSON form.
func MarshalBoundedHandoff(summary string, recent []prompts.HandoffTurn, partial bool) (json.RawMessage, error) {
	m := mainHandoff{Summary: summary, Partial: partial}
	for _, t := range recent {
		m.Recent = append(m.Recent, handoffTurn{Role: t.Role, Text: t.Text})
	}
	return json.Marshal(BoundLogicalHandoff(m))
}

// BoundHandoffContext decodes a raw handoff JSON payload, bounds it under the handoff budget, and returns its summary
// and recent turns.
func BoundHandoffContext(raw json.RawMessage, keepSourcePartial ...bool) (string, []prompts.HandoffTurn, error) {
	var h mainHandoff
	if err := json.Unmarshal(raw, &h); err != nil {
		return "", nil, err
	}
	h = BoundLogicalHandoff(h, keepSourcePartial...)
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	return h.Summary, turns, nil
}

// RenderHandoffJSON renders a stored handoff's public text from its JSON form.
func RenderHandoffJSON(language string, raw json.RawMessage, text string) string {
	var h mainHandoff
	if err := json.Unmarshal(raw, &h); err != nil {
		return text
	}
	return RenderLogicalHandoff(language, h, text)
}
