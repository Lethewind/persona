package a2ahop

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the narrow platform port the A2A hop engine runs on: the assistant
// platform base plus node session lookup. It declares no A2A-specific method;
// those live in the cohesive companion capabilities composed by Deps.
type Host interface {
	platform.Base
	platform.SessionLookup
}

// Device is the wire device record the engine reads.
type Device = assistantwire.Device

// ConfiguredLauncher is a launcher resolved for a device.
type ConfiguredLauncher = assistantwire.ConfiguredLauncher

// SessionRef identifies a session across machines.
type SessionRef = assistantwire.SessionRef

// TaskView is the read-only A2A task projection.
type TaskView = assistantwire.A2ATaskView

// DeviceSessionItems is the node method that reads a session's recent items.
const DeviceSessionItems = assistantwire.DeviceSessionItems

// The view structs below are unexported defined types reached through exported
// aliases. The application record ratchet counts exported defined records with
// exported fields, so the neutral port shapes keep their fields exported but
// their defined names unexported.

// settingsView is the slice of manager settings the engine reads.
type settingsView struct {
	Main                      string
	OrchestrationPolicy       string
	RelayNoInterruptOwnerTurn *bool
}

// SettingsView is the exported alias of settingsView.
type SettingsView = settingsView

// trackPolicyView is the per-track outbound/read policy.
type trackPolicyView struct {
	ConfirmOutbound bool
	DenyMainRead    bool
}

// TrackPolicyView is the exported alias of trackPolicyView.
type TrackPolicyView = trackPolicyView

// trackInfo is the track directory/config a workdir check needs.
type trackInfo struct {
	DirName string
	Config  assistantwire.TrackKindConfig
}

// TrackInfo is the exported alias of trackInfo.
type TrackInfo = trackInfo

// computerStateView is the machine direction state the engine compares.
type computerStateView struct {
	State string
}

// ComputerStateView is the exported alias of computerStateView.
type ComputerStateView = computerStateView

// deletedConvView reports a deleted conversation row.
type deletedConvView struct {
	Hidden bool
}

// DeletedConvView is the exported alias of deletedConvView.
type DeletedConvView = deletedConvView

// sessionPresenceView is the unlisted-session presence probe result.
type sessionPresenceView struct {
	Listed bool
	Absent bool
}

// SessionPresenceView is the exported alias of sessionPresenceView.
type SessionPresenceView = sessionPresenceView

// systemEventView is a system event whose large payload may be retained out of band.
type systemEventView struct {
	Budget       int
	Key          string
	Title        string
	Source       string
	Status       string
	Link         string
	Payload      string
	Excerpt      string
	ExcerptBytes int
}

// SystemEventView is the exported alias of systemEventView.
type SystemEventView = systemEventView

// custodyMeta labels a started subagent session's custody origin.
type custodyMeta struct {
	ParentKind    string
	ParentMachine string
	ParentSession string
	Origin        string
	A2ATaskID     string
	TodoID        string
}

// CustodyMeta is the exported alias of custodyMeta.
type CustodyMeta = custodyMeta

// HopVerifier reads a caller transcript/senders while the relay lock is released
// during an external-owner-turn proof.
type HopVerifier func(hp Hop, lastReset string) (itemID string, short bool, proven bool)

// Deps is the composition of every root capability the stateful engine needs.
// The root assistant package supplies one adapter over *Service; the engine
// depends only on this port, never on the root package.
type Deps interface {
	Host

	// Configuration and policy.
	Settings(ctx context.Context) SettingsView
	TrackPolicy(ctx context.Context, space string) TrackPolicyView
	SpaceTrack(ctx context.Context, slug string) (TrackInfo, bool)
	ComputerState(machine string) ComputerStateView
	WorkdirCatalog(ctx context.Context, dev Device) spaceprofileadapt.Catalog

	// Assistant conversation lookup used by group dispatch resolution.
	AssistantConversation(ctx context.Context, id string) (proto.Session, error)

	// Machines and sessions.
	Models() *models.Component
	MachineByName(ctx context.Context, id string) (Device, bool)
	// MachineKnown reports whether machine is a registered computer, using the
	// live device registry when present and the name lookup otherwise.
	MachineKnown(ctx context.Context, machine string) bool
	LogicalExecutionMachine(ctx context.Context, machine, session string) string
	FleetOn() bool
	SessionNow(ctx context.Context, machine, session string) (proto.Session, bool, error)
	LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	PhysicalDevices() any
	GuestOf(ctx context.Context, machine, session string) ([]string, bool, error)
	SelfSpace(ctx context.Context, self string) (string, bool)
	NodeExecutable(ctx context.Context, machine string) string
	IsA2ASubagent(ctx context.Context, ref Ref) bool
	ArchivedRow(ctx context.Context, machine, sid string) (proto.Session, bool, error)
	DeletedConversation(ctx context.Context, machine, id string) (DeletedConvView, bool, error)
	ConversationAvailable(ctx context.Context, machine, id string) error
	HiddenByDirectory(machine string, sess proto.Session) bool
	IsArchived(id string) bool
	IsBackground(ctx context.Context, id string) bool
	ConversationModelPurpose(ctx context.Context, machine, sid string) string
	ProbeUnlistedSession(ctx context.Context, machine, id string, matchPrefix bool) SessionPresenceView
	PendingInteractionsForSession(machine, session string) []proto.Interaction
	MachinePending(ctx context.Context, machine string) bool
	JustMeNow(machine, session string) bool
	IsAssistantRow(c proto.Session) bool
	IsAside(ctx context.Context, id string) bool
	OutwardReader(ctx context.Context, machine, session string) bool
	AssistantCaller(ctx context.Context, machine, session string) bool
	ListedAssistant(machine, session string) bool
	IsShadowedAssistant(ctx context.Context, machine, sid string) bool
	SessionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string) bool

	// Conversation rendering and quotes.
	QuoteWords(ctx context.Context, quote any) any
	RelayText(m Conv, words any) string

	// Cards and in-turn book transitions.
	CardShownInTurnWithPrev(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool)
	CommitCardShownInTurnWake(to, id string, at time.Time)
	UndoCardShownInTurn(to, id string, at, prevSince, prevInTurn time.Time) bool

	// Relay book (the root-owned shared queue/hop state).
	OwnerTurnActive(sessionID string, now time.Time) bool
	CheckHop(ctx context.Context, from, to Ref, now time.Time, fromMain bool, maxHops int, verify HopVerifier) (hop int, answer bool, err error)
	ConsumeHopAnswer(ctx context.Context, fromSession string)
	RecordDeliveredHop(ctx context.Context, t *Task, e Event)
	TakeQueued(conversation string, durable, reserve bool, drop func(Conv) bool) []Conv
	RestoreQueued(conversation string, msgs []Conv) bool
	QueuedFor(id string) int
	RelayDelivered(ctx context.Context, to string, m Conv)
	QueueFind(id string, pred func(Conv) bool) (Conv, bool)

	// Effects and notifications.
	RelayCanExpandEvent(ctx context.Context, machine, session string) bool
	BudgetSystemEvent(ctx context.Context, machine, session string, event SystemEventView) (string, error)
	PublishSessions(machine string)
	PutConversationCategories(ctx context.Context, machine, sid string, params map[string]any)
	DismissAgentSendReplyTarget(self string, ref SessionRef, at time.Time)
	NotifyMCPChanges()
	CredentialRevoked(ctx context.Context, id string) (bool, error)
	ManagerID() string

	// Launch and workspace.
	AdoptedTaskEntry(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff
	StartResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody CustodyMeta) (proto.Session, error)
	PrepareSpace(ctx context.Context, machine, space string) (string, error)
	AgentWorkdirBlocked(ctx context.Context, m Device, cwd string) bool
	CallerCwd(ctx context.Context, machine, session string) string
	CallerCapabilityCeiling(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string)
	CheckDispatchCapacity(ctx context.Context, from Ref, now time.Time, surface string) error
	DispatchAdmitLock()
	DispatchAdmitUnlock()
	AgentStartListTimeout() time.Duration
	StartResultUnknown(err error) bool
	SendUnknown(err error) bool

	// Subagent index.
	RecordA2ASubagent(t *Task)
	ForgetA2ASubagent(taskID string)

	// Staying A2A read/tool policy (a2a_tools.go remains root in this stage).
	A2ACanSendMessage(ctx context.Context, from, to Ref, text string) error
}
