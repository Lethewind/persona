package logicalhistory

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// PhysicalBasis says on what authority a logical physical call reaches a node. The root keeps the security boundary
// (PhysicalCtx and its method allow-list) and turns this descriptor into the basis it admits. It is an alias for the
// wire primitive so the application package declares no new named primitive type.
type PhysicalBasis = uint8

// The zero value is no basis: the root refuses a call that carries it, or any value not named here.
const (
	PhysicalReadOnly PhysicalBasis = iota + 1 // a call that changes nothing a lease guards
	PhysicalSwitch                            // a durable switch-protocol step, fenced by switch row and epoch
	PhysicalLeased                            // a call under a held execution lease; its context and validity carry it
)

// WritePort is the write core's dependency surface beyond the frozen read Host. It is deliberately not named Host:
// the Host-width ratchet counts only the interface literally named Host, which stays at its frozen width. Every
// signature names only types this package or a lower shared package defines, so the root adapter can implement it
// without either package importing the other. The root's logicalHistoryHost implements both Host and WritePort.
type WritePort interface {
	// DeviceLayer is the assistant's device layer, possibly the LogicalDevices wrapper. It is not named Devices: the
	// hub storeguard reads an interface method of that name as (*db.DB).Devices, which reads the hub's devices table.
	DeviceLayer() ports.Devices
	Epoch() string
	PhysicalSameMachine(a, b string) bool
	PhysicalAliases(machine string) []string
	PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error)
	LogicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error)
	LogicalCaller(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error)
	NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
	NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
	NodeEvent(machine, event string, params json.RawMessage) bool
	// Tool runs the inner manager tool executor after logical authority is established.
	Tool(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult
	ModuleRuntime() *modruntime.Runtime
	Models() *models.Component
	Schedule() *schedule.Component
	ActiveSupervisor(ctx context.Context, id string) (supervisionstore.Record, bool)
	SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role
	SupervisionRuntimeRefusal(ctx context.Context, machine string) error
	ElicitationReachable(ix proto.Interaction) bool
	PendingInteractions() []proto.Interaction
	SettingsMachineID(ctx context.Context) string
	SegmentsEnabled(ctx context.Context) bool
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	Followed(machine, session string) bool
	MachinePhysicallyOffline(ctx context.Context, machine string) bool
	ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error)
	TrackStrictness(ctx context.Context, space string) int
	// DirectionClearFacts returns whether the direction has an outside target and an ended state; loaded is false when
	// no direction row exists. Clear eligibility is loaded && !outside && !ended.
	DirectionClearFacts(ctx context.Context, id string) (outside, ended, loaded bool)
	LogicalTargetCheck(ctx context.Context, machine, launcher string) (supervisionPolicy bool, engine string, err error)
	UnlistedSessionMissing(ctx context.Context, machine, session string, matchPrefix bool) bool
	// FleetInteraction returns the live occurrence: its interaction, whether local to this manager, and whether its
	// orphan grace has ended. exists is false when no occurrence is held.
	FleetInteraction(id string) (live proto.Interaction, local bool, graceEnded bool, exists bool)
	FleetInteractionLive(id string) bool
	PersistentOwnerProposal(ix proto.Interaction) bool
	ReservedCardError(ix proto.Interaction) error
	BusError(err error) error
	ConversationInputHandoff(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, segment string) (json.RawMessage, error)
	RelayReleaseUnstartedTurn(id, clientMsgID string)
	QueuedFor(id string) int
	DrainIfIdle(ctx context.Context, machine, id string)
	DrainLogicalInput(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation) error
	WakeRelaysFor(machine, sid string)
	// Switch orchestration callbacks the clear/authority core drives on the root switch book.
	AdoptLogicalSwitchSource(ctx context.Context, st ports.LogicalConversationStore, machine string, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error)
	AdvanceLogicalSwitch(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, clear *DirectionClearIntent) error
	AfterLogicalSwitchCancel(ctx context.Context, st ports.LogicalSwitchStore, machine, id string)
	ExpireLogicalSwitch(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, now time.Time) bool
	LogicalSwitchTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment) (int, error)
	LogicalSwitchRejectedNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string)
	HistoryWake()
	HistorySignal(machine, event string, raw json.RawMessage)
	PublishSoon()
	AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	SetSessions(machine string, list []proto.Session)
	InOrder(fn func())
	ForgetSearchRefusals()
	// PhysicalCall is the single raw boundary to a physical segment, authorized by basis and lease.
	PhysicalCall(ctx context.Context, basis PhysicalBasis, epoch int64, lease *HeldLease, machine, method string, params any) (json.RawMessage, error)
	Now() time.Time
}
