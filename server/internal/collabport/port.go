// Package collabport is the narrow boundary between the extension manager root
// (internal/extmgr) and the multi-agent collaboration engine (internal/collab).
//
// The manager owns the HTTP routes, the settings gate, the Messages source and
// the member transport; the concrete engine, its snapshot store, executor and
// messaging adapter stay in internal/collab. extmgr depends only on the interfaces,
// sentinel errors and pure helpers declared here, so the manager compiles and
// keeps serving its other sources when the concrete engine is not linked or is
// switched out of a trimmed build: Factory returns nil and the collab routes
// answer the same unavailable/off responses as a failed start.
//
// The concrete package registers its factory through Provide while the
// composition root initializes (the same provider-seam pattern as internal/botport).
// Every type uses the stable collabwire contract or the SDK wire types; this
// package holds no state and no business logic beyond the one pure eligibility
// predicate the Feishu liaison needs, shared with the engine's scheduler.
//
//persona:layer library
package collabport

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collabwire"
)

// Sentinel errors are the engine's stable outcome vocabulary. The concrete
// package aliases these exact values so errors.Is works across the boundary and
// the HTTP status mapping in extmgr is unchanged.
var (
	ErrNotFound            = errors.New("collab: entity not found")
	ErrDuplicateEntity     = errors.New("collab: duplicate entity")
	ErrInvalidInput        = errors.New("collab: invalid input")
	ErrInvalidPolicy       = errors.New("collab: invalid or unsupported run policy")
	ErrInvalidTransition   = errors.New("collab: invalid run state transition")
	ErrNotGroupMember      = errors.New("collab: participant is not a member of the group")
	ErrUnauthorizedSpeaker = errors.New("collab: participant does not hold authorization for this action")
	ErrStaleTurnPermit     = errors.New("collab: stale or mismatched single-turn permit")
	ErrGuardrailTripped    = errors.New("collab: run stopped by safety guardrail")
	ErrDispatchDenied      = errors.New("collab: owner declined this dispatch")
	ErrUnreachableMember   = errors.New("collab: no transport reaches this member")
)

// EventListener receives structured CollabEvents emitted during group, run and
// org transitions.
type EventListener func(collabwire.CollabEvent)

// MessagingChangedSink receives contributes.messaging change notifications.
type MessagingChangedSink func(wire.MessagingChanged)

// TurnTransport reaches a member: it hands the prompt over and waits for the
// member's one answer. It is structurally identical to collab.TurnTransport.
type TurnTransport interface {
	DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error)
}

// Engine is the narrow read/write surface the manager's routes and Feishu
// liaison call. Every method uses only collabwire value types.
type Engine interface {
	ListGroups(ctx context.Context) ([]collabwire.Group, error)
	CreateGroupWithMembers(ctx context.Context, req collabwire.CreateGroupRequest, members []collabwire.AddMemberRequest) (collabwire.Group, []collabwire.GroupMember, error)
	GetGroup(ctx context.Context, id collabwire.GroupID) (collabwire.Group, error)
	JoinMember(ctx context.Context, req collabwire.AddMemberRequest) (collabwire.GroupMember, error)
	ListMembers(ctx context.Context, groupID collabwire.GroupID) ([]collabwire.GroupMember, error)
	ListRuns(ctx context.Context, groupID collabwire.GroupID) ([]collabwire.GroupRun, error)
	GetRun(ctx context.Context, runID collabwire.GroupRunID) (collabwire.GroupRun, error)
	ListGroupMessages(ctx context.Context, groupID collabwire.GroupID, beforePos, afterPos int64, limit int) ([]collabwire.GroupMessage, bool, bool, error)
	Budget(ctx context.Context, groupID collabwire.GroupID) (collabwire.BudgetView, error)
	Takeover(ctx context.Context, groupID collabwire.GroupID, actorID collabwire.ParticipantID, reason string) (collabwire.Group, *collabwire.GroupRun, error)
	PauseRun(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, reason string) (collabwire.Group, *collabwire.GroupRun, error)
	EndRun(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, reason string) (collabwire.Group, *collabwire.GroupRun, error)
	InterruptDeliveries(ctx context.Context) error
	SubscribeEvents(fn EventListener)
	StartRoundtable(ctx context.Context, req collabwire.StartRoundtableRequest) (collabwire.GroupRun, error)
	AddAnnotation(ctx context.Context, req collabwire.AddAnnotationRequest) (collabwire.GroupMessage, error)
	RevisionAuthor(ctx context.Context, req collabwire.AuthorRevisionRequest) (collabwire.GroupMember, error)
	RequestAuthorRevision(ctx context.Context, req collabwire.AuthorRevisionRequest) (collabwire.PostMessageResult, error)
	Message(ctx context.Context, groupID collabwire.GroupID, msgID collabwire.GroupMessageID) (collabwire.GroupMessage, error)
	PostDirectedMessage(ctx context.Context, runID collabwire.GroupRunID, req collabwire.PostMessageRequest) (collabwire.PostMessageResult, error)
	ConfirmRoundtableAgenda(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, agenda []string) (collabwire.GroupRun, error)
	EditMessage(ctx context.Context, req collabwire.EditMessageRequest) (collabwire.GroupMessage, error)
}

// Executor drives issued turns and chair summaries.
type Executor interface {
	Start()
	Wait()
	Close()
	Summarize(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string, done func(error))
}

// MessagingAdapter serves the in-process /api/v1/messaging/collab HTTP routes.
type MessagingAdapter interface {
	Handler() http.Handler
}

// KVLoader loads the persisted collab snapshot; KVSaver stores one snapshot.
type KVLoader func() ([]byte, error)
type KVSaver func([]byte) error

// EngineFactory builds the concrete engine and its companions from the manager's
// storage callbacks and host hooks. The composition root supplies it; a build
// without the engine leaves the registry empty.
type EngineFactory interface {
	// NewKVEngine builds the snapshot-backed store and engine from load/save
	// callbacks, exactly as collab.NewKVStore plus collab.NewEngine.
	NewKVEngine(load KVLoader, save KVSaver, sink MessagingChangedSink) (Engine, error)
	// NewMemoryEngine builds an in-memory engine for hubs without Postgres.
	NewMemoryEngine(sink MessagingChangedSink) Engine
	// NewMessagingAdapter builds the Messages HTTP adapter over an engine.
	NewMessagingAdapter(engine Engine, ownerID collabwire.ParticipantID, ownerName string) MessagingAdapter
	// NewExecutor builds the turn executor over an engine and transport.
	NewExecutor(engine Engine, transport TurnTransport, logf func(string, ...any)) Executor
}

var provided EngineFactory

// Provide registers the collab engine factory (init only, from the composition
// root). A second registration is a programming defect.
func Provide(factory EngineFactory) {
	if provided != nil {
		panic("collabport: provided twice")
	}
	provided = factory
}

// Factory reports the registered factory, or nil when the engine is not part of
// the build.
func Factory() EngineFactory { return provided }

// CollabMessagingItem returns the contributes.messaging manifest item for the
// first-party "collab" source. It is pure and stable.
func CollabMessagingItem() wire.MessagingItem {
	return wire.MessagingItem{
		ID:   collabwire.MessagingSourceID,
		Name: collabwire.MessagingSourceName,
		Icon: "chat",
		Capabilities: []string{
			wire.MessagingCapabilitySend,
			wire.MessagingCapabilityRead,
			wire.MessagingCapabilityPinned,
			wire.MessagingCapabilityMentions,
			wire.MessagingCapabilityReactions,
			wire.MessagingCapabilityEditHistory,
		},
	}
}

// RequiresOwnerDraftRelay reports whether a personal Agent member can only
// receive a draft the owner forwards by hand, because it lacks structured-reply
// correlation or non-impersonating sends. This is the scheduler's own rule; the
// concrete collab engine delegates its internal predicate here so the boundary
// and the scheduler share one implementation.
func RequiresOwnerDraftRelay(m collabwire.GroupMember) bool {
	if collabwire.HasBindingCapability(m.Binding, collabwire.BindingCapabilityDraftRelayOnly) {
		return true
	}
	if m.Kind != collabwire.ParticipantKindPersonalAgent && m.Binding.EndpointKind != collabwire.BindingEndpointKindEnsembleRelay {
		return false
	}
	return !collabwire.HasBindingCapability(m.Binding, collabwire.BindingCapabilityStructuredReply) ||
		!collabwire.HasBindingCapability(m.Binding, collabwire.BindingCapabilityNonImpersonatingSend)
}

// CanSpeakAtRoundtable lets an invitation preview use exactly the scheduler's
// eligibility rules: no human or observer, and not a draft-relay-only member.
func CanSpeakAtRoundtable(m collabwire.GroupMember) bool {
	if m.Kind == collabwire.ParticipantKindHuman || m.Role == collabwire.GroupMemberRoleObserver {
		return false
	}
	return !RequiresOwnerDraftRelay(m)
}
