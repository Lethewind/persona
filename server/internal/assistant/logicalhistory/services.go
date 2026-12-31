package logicalhistory

import (
	"context"
	"encoding/json"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"time"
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

// Narrow domain collaboration ports for logicalhistory consumers. Each consumer field on Component holds only its
// own domain port; none is embedded in Host or re-aggregated into one wide interface.

type DeviceServices interface {
	DeviceLayer() ports.Devices
	Epoch() string
	PhysicalSameMachine(a, b string) bool
	PhysicalAliases(machine string) []string
	PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error)
	RootMachine(machine, session string) string
	SameConversationMachine(session, a, b string) bool
	LogicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error)
	LogicalCaller(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error)
	NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
	NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
	NodeEvent(machine, event string, params json.RawMessage) bool
	Tool(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult
	ModuleRuntime() *modruntime.Runtime
	PhysicalCall(ctx context.Context, basis PhysicalBasis, epoch int64, lease *HeldLease, machine, method string, params any) (json.RawMessage, error)
	Now() time.Time
	MachinePhysicallyOffline(ctx context.Context, machine string) bool
	Followed(machine, session string) bool
}

type DeliveryServices interface {
	RelayReleaseUnstartedTurn(id, clientMsgID string)
	QueuedFor(id string) int
	DrainIfIdle(ctx context.Context, machine, id string)
	WakeRelaysFor(machine, sid string)
	ApplyQueuedRoutedWake(ctx context.Context, to string, params map[string]any) (context.Context, error)
	ApplyStoredRoutedWake(ctx context.Context, raw json.RawMessage) (context.Context, error)
	FollowHandoffEnded(c *db.LogicalConversation, op *db.ConversationSwitch, reason string)
	RelayExecutionSnapshot(ctx context.Context, machine, id string, fresh bool) (queued int, known, draining, held, recovering bool, blocker string, compactPending bool)
	CheckRoutedWake(ctx context.Context, method string) error
	PutSupervisionInstructions(ctx context.Context, machine, id string, params map[string]any) error
}

type HistoryFeedServices interface {
	HistoryWake()
	HistorySignal(machine, event string, raw json.RawMessage)
	PublishSoon()
	AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	AppendFeedOnce(ctx context.Context, id, conversation, kind, ref string, body any) (fresh bool, err error)
	SetSessionsFromNode(machine string, list []proto.Session, p Projection)
	InOrder(fn func())
	ForgetSearchRefusals()
	ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error)
	TrackStrictness(ctx context.Context, space string) int
}

type ModelServices interface {
	Models() *models.Component
	FollowsDefault(ctx context.Context, machine, session string) (follows bool, purpose string)
	ConversationModelSource(ctx context.Context, machine, id string) modelhttp.Source
	StartPermissionModeSupported(ctx context.Context, machine, used, mode string) bool
	FingerprintSegmentTurn(ctx context.Context, params map[string]any) error
	LogicalTarget(ctx context.Context, machine, launcher, resume string) (devicewire.SegmentTarget, error)
	SegmentEngine(ctx context.Context, machine string) func(string) (string, error)
}

type SupervisionServices interface {
	ActiveSupervisor(ctx context.Context, id string) (supervisionstore.Record, bool)
	SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role
	SupervisionRuntimeRefusal(ctx context.Context, machine string) error
	SupervisionInstructions(ctx context.Context, machine, id string) (string, error)
	IsBackground(ctx context.Context, id string) bool
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	IsConfirmedVisitor(ctx context.Context, machine, id string) bool
	PendingInteractions() []proto.Interaction
	ElicitationReachable(ix proto.Interaction) bool
	PersistentOwnerProposal(ix proto.Interaction) bool
	ReservedCardError(ix proto.Interaction) error
	FleetInteraction(id string) (live proto.Interaction, local bool, graceEnded bool, exists bool)
	FleetInteractionLive(id string) bool
	BusError(err error) error
	UnlistedSessionMissing(ctx context.Context, machine, session string, matchPrefix bool) bool
}

type SpaceDirectionServices interface {
	DirectionClearFacts(ctx context.Context, id string) (outside, ended, loaded bool)
	DirectionNames(ctx context.Context) (names map[string]string, titles map[string]string)
	Directions() DirectionNotes
	SegmentTodos(ctx context.Context, sid, machine, summary string) string
	IsAssistantRow(row proto.Session) bool
	ManagerOriginDecision(ctx context.Context, machine, session, startOrigin string, newConversation bool) (string, bool)
	NoteConversationSpaces(ctx context.Context, rows []db.ConversationSpace)
	PrepareSpaceOnce(ctx context.Context, machine, space string, onlyChanged, requireSkills bool) (string, bool, error)
	LookupConversationMachine(ctx context.Context, session string) (machine string, known bool, err error)
	RetireOpenPlans(ctx context.Context, rotation string)
	CancelMachineFallback(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation) error
	MachineFallbackReady(ctx context.Context, c *db.LogicalConversation, p convswitch.LogicalSwitchRequest) bool
	MachineFallbackValid(ctx context.Context, machine, id string, c *db.LogicalConversation, p convswitch.LogicalSwitchRequest) bool
	SyncAgyIdleCompactionToNodes(ctx context.Context)
	PutSessionProcess(ctx context.Context, leader bool, params map[string]any)
	PutCompactWindow(ctx context.Context, machine, sid string, params map[string]any, tracked bool)
	CompactRole(ctx context.Context, machine, sid string) string
	PutCacheKeepalive(ctx context.Context, machine, id string, main bool, params map[string]any)
	ResumeSetupRelays(ctx context.Context, machine, sid string)
	ResetStanding(machine, sid string)
}

type ScheduleServices interface {
	Schedule() ScheduleFollowup
	WakeSchedule()
}

type SwitchPlatformServices interface {
	Settings(ctx context.Context) devicewire.SwitchSettings
	SegmentsEnabled(ctx context.Context) bool
	Convswitch() *convswitch.Component
	SegmentSkillsMissingError() error
	StandalonePermissionStaleError() error
}

// DirectionNotes is the direction owner's note carry settlement the switch handoff needs.
type DirectionNotes interface {
	SettleNotes(ctx context.Context, carry *directionowner.NotesCarry, taken bool)
}

// ScheduleFollowup is the schedule owner's follow-up model guard.
type ScheduleFollowup interface {
	KeepsFollowupModel(ctx context.Context, machine, sid string, params map[string]any) bool
}
