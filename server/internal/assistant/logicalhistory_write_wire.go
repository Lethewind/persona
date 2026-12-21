package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The write core of logicalhistory reaches the root through this narrowed port. It is implemented by the same
// logicalHistoryHost that implements the frozen read Host, but the port is a separate interface: the Host-width ratchet
// counts only the interface literally named Host, so these callbacks do not widen it. Every signature names only types
// the component or a lower shared package defines; the root keeps the security boundary (PhysicalCtx) here.
var _ logicalhistory.WritePort = logicalHistoryHost{}

// Tool is the assistant's assistant.tool entry point: the component first establishes logical authority, then runs
// the inner executor below through WritePort.Tool.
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

func (h logicalHistoryHost) DeviceLayer() ports.Devices { return h.s.devs }

func (h logicalHistoryHost) Epoch() string { return h.s.epoch }

func (h logicalHistoryHost) PhysicalSameMachine(a, b string) bool {
	return h.s.physicalSameMachine(a, b)
}

func (h logicalHistoryHost) PhysicalAliases(machine string) []string {
	return h.s.physicalAliases(machine)
}

func (h logicalHistoryHost) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return h.s.physicalLogicalIndex(index, machine, session)
}

func (h logicalHistoryHost) LogicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return h.s.logicalCall(ctx, machine, method, raw)
}

func (h logicalHistoryHost) LogicalCaller(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error) {
	return h.s.logicalCaller(ctx, machine, session)
}

func (h logicalHistoryHost) NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return h.s.nodeRequest(ctx, machine, method, params)
}

func (h logicalHistoryHost) NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return h.s.nodeAnswer(ctx, machine, method, params)
}

func (h logicalHistoryHost) NodeEvent(machine, event string, params json.RawMessage) bool {
	return h.s.nodeEvent(machine, event, params)
}

func (h logicalHistoryHost) Tool(ctx context.Context, call ToolCall) proto.ToolResult {
	return h.s.tool(ctx, call)
}

func (h logicalHistoryHost) ModuleRuntime() *modruntime.Runtime { return &h.s.moduleRuntime }

func (h logicalHistoryHost) Models() *models.Component { return h.s.models() }

func (h logicalHistoryHost) Schedule() *schedule.Component { return h.s.schedule() }

func (h logicalHistoryHost) ActiveSupervisor(ctx context.Context, id string) (supervisionstore.Record, bool) {
	return h.s.activeSupervisor(ctx, id)
}

func (h logicalHistoryHost) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return h.s.supervisionRoleOf(ctx, id)
}

func (h logicalHistoryHost) SupervisionRuntimeRefusal(ctx context.Context, machine string) error {
	return h.s.supervisionRuntimeRefusal(ctx, machine)
}

func (h logicalHistoryHost) ElicitationReachable(ix proto.Interaction) bool {
	return h.s.elicitationReachable(ix)
}

func (h logicalHistoryHost) PendingInteractions() []proto.Interaction {
	return h.s.pendingInteractions()
}

func (h logicalHistoryHost) SettingsMachineID(ctx context.Context) string {
	return h.s.settingsMachineID(ctx)
}

func (h logicalHistoryHost) SegmentsEnabled(ctx context.Context) bool {
	return h.s.segmentsEnabled(ctx)
}

func (h logicalHistoryHost) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return h.s.guestOf(ctx, machine, session)
}

func (h logicalHistoryHost) Followed(machine, session string) bool {
	return h.s.followed(machine, session)
}

func (h logicalHistoryHost) MachinePhysicallyOffline(ctx context.Context, machine string) bool {
	return h.s.machinePhysicallyOffline(ctx, machine)
}

func (h logicalHistoryHost) ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	return h.s.readNotedSpaces(ctx, ids)
}

func (h logicalHistoryHost) TrackStrictness(ctx context.Context, space string) int {
	return h.s.trackPolicy(ctx, space).strictness()
}

func (h logicalHistoryHost) DirectionClearFacts(ctx context.Context, id string) (outside, ended, loaded bool) {
	d, _, loaded := h.s.directionSnapshot(ctx, id)
	return d.Outside != nil, d.EndedAt != nil, loaded
}

func (h logicalHistoryHost) LogicalTargetCheck(ctx context.Context, machine, launcher string) (supervisionPolicy bool, engine string, err error) {
	target, err := h.s.logicalTarget(ctx, machine, launcher)
	if err != nil {
		return false, "", err
	}
	return target.SupervisionPolicy, target.Engine, nil
}

func (h logicalHistoryHost) UnlistedSessionMissing(ctx context.Context, machine, session string, matchPrefix bool) bool {
	return h.s.probeUnlistedSession(ctx, machine, session, matchPrefix) == sessionPresenceMissing
}

func (h logicalHistoryHost) FleetInteraction(id string) (live proto.Interaction, local bool, graceEnded bool, exists bool) {
	h.s.fleet.mu.Lock()
	p := h.s.fleet.interactions[id]
	h.s.fleet.mu.Unlock()
	if p == nil {
		return proto.Interaction{}, false, false, false
	}
	return p.ix, p.local != nil, p.graceEnded, true
}

func (h logicalHistoryHost) FleetInteractionLive(id string) bool {
	h.s.fleet.mu.Lock()
	_, ok := h.s.fleet.interactions[id]
	h.s.fleet.mu.Unlock()
	return ok
}

func (h logicalHistoryHost) PersistentOwnerProposal(ix proto.Interaction) bool {
	return persistentOwnerProposal(ix)
}

func (h logicalHistoryHost) ReservedCardError(ix proto.Interaction) error {
	if reservedCard(ix) {
		return errReservedCard
	}
	return nil
}

func (h logicalHistoryHost) BusError(err error) error { return busError(err) }

func (h logicalHistoryHost) ConversationInputHandoff(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, segment string) (json.RawMessage, error) {
	return conversationInputHandoff(ctx, st, c, segment)
}

func (h logicalHistoryHost) RelayReleaseUnstartedTurn(id, clientMsgID string) {
	b := &h.s.relays
	b.mu.Lock()
	if turn, ok := b.ownerTurns[id]; ok && clientMsgID != "" && turn.clientMsgID == clientMsgID && !turn.working {
		delete(b.ownerTurns, id)
	}
	b.mu.Unlock()
}

func (h logicalHistoryHost) QueuedFor(id string) int { return h.s.queuedFor(id) }

func (h logicalHistoryHost) DrainIfIdle(ctx context.Context, machine, id string) {
	h.s.drainIfIdle(ctx, machine, id)
}

func (h logicalHistoryHost) DrainLogicalInput(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation) error {
	return h.s.drainLogicalInput(ctx, st, c)
}

func (h logicalHistoryHost) WakeRelaysFor(machine, sid string) { h.s.wakeRelaysFor(machine, sid) }

func (h logicalHistoryHost) AdoptLogicalSwitchSource(ctx context.Context, st ports.LogicalConversationStore, machine string, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error) {
	return h.s.adoptLogicalSwitchSource(ctx, st, machine, id, row, known, offlineSource)
}

func (h logicalHistoryHost) AdvanceLogicalSwitch(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, clear *logicalhistory.DirectionClearIntent) error {
	return h.s.advanceLogicalSwitch(ctx, st, c, clear)
}

func (h logicalHistoryHost) AfterLogicalSwitchCancel(ctx context.Context, st ports.LogicalSwitchStore, machine, id string) {
	h.s.afterLogicalSwitchCancel(ctx, st, machine, id)
}

func (h logicalHistoryHost) ExpireLogicalSwitch(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, now time.Time) bool {
	return h.s.expireLogicalSwitch(ctx, st, c, now)
}

func (h logicalHistoryHost) LogicalSwitchTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment) (int, error) {
	return h.s.logicalSwitchTail(ctx, c, source)
}

func (h logicalHistoryHost) LogicalSwitchRejectedNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	h.s.logicalSwitchRejectedNotice(ctx, c, op, reason)
}

func (h logicalHistoryHost) HistoryWake() { h.s.historyWake() }

func (h logicalHistoryHost) HistorySignal(machine, event string, raw json.RawMessage) {
	h.s.historySignal(machine, event, raw)
}

func (h logicalHistoryHost) PublishSoon() { h.s.publishSoon() }

func (h logicalHistoryHost) AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (FeedItem, bool, error) {
	return h.s.appendFeedItem(ctx, id, once, conversation, kind, ref, body, at)
}

func (h logicalHistoryHost) SetSessions(machine string, list []proto.Session) {
	h.s.setSessions(machine, list)
}

func (h logicalHistoryHost) InOrder(fn func()) { h.s.inOrder(fn) }

func (h logicalHistoryHost) ForgetSearchRefusals() {
	if search := h.s.search.Load(); search != nil {
		search.ForgetRefusals()
	}
}

// PhysicalCall is the single raw boundary to a physical segment. It rebuilds the root's PhysicalCtx basis from the port
// descriptor and the lease the component holds (any other descriptor leaves it zero, which admit refuses).
func (h logicalHistoryHost) PhysicalCall(ctx context.Context, basis logicalhistory.PhysicalBasis, epoch int64, lease *logicalhistory.HeldLease, machine, method string, params any) (json.RawMessage, error) {
	var pc PhysicalCtx
	switch basis {
	case logicalhistory.PhysicalSwitch:
		pc = switchProtocolPhysical(ctx, epoch)
	case logicalhistory.PhysicalLeased:
		pc = leasedPhysical(lease)
	case logicalhistory.PhysicalReadOnly:
		pc = readOnlyPhysical(ctx)
	}
	return h.s.logicalPhysical(pc, machine, method, params)
}

func (h logicalHistoryHost) Now() time.Time {
	if h.s.logicalInputClock != nil {
		return h.s.logicalInputClock()
	}
	return time.Now()
}
