// Package topics is a conversation's topic board (docs/assistant/assistant.md "Conversation topics"): the model's
// organization of what a conversation is about after its settled turns, the owner's own topics and corrections, the
// proof that a topic was handed off, the board's routes and change events, the topics' section of <persona-context>
// and their compaction recovery entry, and the topic summaries of the conversation list. It moved out of the
// assistant root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the
// rest of the assistant only through its Host, and the root reaches it only through its exported methods. What it
// reads of the to-do and direction state stays in the root beside that state (the conversation_topics_todo_*.go
// files), and so do the root's integration tests of the topics.
//
// Automatic organization is the only scheduling this component derives from conversation events. Its setting gates
// every automatic pass and retry: while off, no automatic job starts and no automatic organization write is
// committed. Board reads, list summaries and filters, owner edits and an explicit refresh stay available, and
// restarting the component leaves the stored board's read projections unchanged.
//
//persona:layer application
package topics

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/memorybridge"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the topics take from the rest of the assistant: the platform's base and routes, and what they ask of
// the other parts, each the root Service's member it names (docs/server/architecture.md "The assistant root
// package"). The root's topics_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// ConversationLink is the assistant's link to a conversation, which a topic's source link extends
	// (logicalhistory.Component.ConversationLink).
	ConversationLink(session, machine string) string
	// AutoOn says whether the topics are organized after settled turns (Service.conversationTopicsAutoOn).
	AutoOn(ctx context.Context) bool
	// ContextOn says whether the open topics go into <persona-context> and compaction recovery
	// (Service.conversationTopicsContextOn).
	ContextOn(ctx context.Context) bool
	// ConversationEvent tells the apps that watch conversation what changed in it (Service.conversationEvent).
	ConversationEvent(ctx context.Context, conversation string, ev any)
	// HistoryEligible says whether durable history keeps machine's conversation sid (Service.historyEligible).
	HistoryEligible(ctx context.Context, machine string, sid string) bool
	// HistorySession is machine's session sid as it lists it; false when it lists none (Service.historySession).
	HistorySession(ctx context.Context, machine string, sid string) (proto.Session, bool)
	// IsBackgroundSession says whether id is a background conversation (Service.isBackgroundSession).
	IsBackgroundSession(ctx context.Context, id string) bool
	// IsGuest says whether machine's session is a guest's (Service.isGuest).
	IsGuest(ctx context.Context, machine string, session string) bool
	// KnowledgeModel provides the configured knowledge model for automatic organization.
	KnowledgeModel() JSONModel
	// LogicalChanged tells the logical conversations' readers that one changed (Service.logicalChanged).
	LogicalChanged()
	// LogicalConversationSpace is the space logical conversation c runs in; false when it is not known
	// (Service.logicalConversationSpace).
	LogicalConversationSpace(ctx context.Context, c *db.LogicalConversation) (string, bool)
	// LogicalFullItem is one item of logical conversation c in full (Service.logicalFullItem).
	LogicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p durablehistory.Params) (json.RawMessage, error)
	// LogicalHistoryPage is a page of logical conversation c's history, read through st
	// (Service.logicalHistoryPage).
	LogicalHistoryPage(ctx context.Context, st LogicalStore, c *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error)
	// NoteSpace notes the space machine's conversation id runs in, from its listed row or as the main
	// conversation's; false when it is neither (Service.conversationTopicNoteSpace).
	NoteSpace(ctx context.Context, machine string, id string, row proto.Session, listed bool) bool
	// Persistent says whether the board of machine's conversation id outlives the conversation
	// (Service.conversationTopicBoardPersistent).
	Persistent(ctx context.Context, machine string, id string) bool
	// PhysicalAliases lists all ids for the physical machine (Service.physicalAliases).
	PhysicalAliases(machine string) []string
	// PhysicalHistoryCall is a history call to machine (Service.physicalHistoryCall).
	PhysicalHistoryCall(ctx context.Context, machine string, method string, p any, out any) error
	// PhysicalSameMachine says whether two machine ids name one physical machine (Service.physicalSameMachine).
	PhysicalSameMachine(a string, b string) bool
	// RecoverySpace is the space a compaction recovery hook belongs to; false when the topics stay out of it
	// (Service.conversationTopicsRecoverySpace).
	RecoverySpace(ctx context.Context, p assistantwire.ContextParams) (string, bool)
	// RequestMachine is the machine a request's conversation id runs on (Service.conversationTopicRequestMachine).
	RequestMachine(ctx context.Context, id string) string
	// SourceExecutionIdentity identifies the session's original engine for adoption, falling back to the
	// configured launcher when the listed session has no usable identity.
	SourceExecutionIdentity(ctx context.Context, machine string, row proto.Session, listed bool) string
	// SpaceConversationOnMachine is conversation id on machine, within the space in names
	// (Service.spaceConversationOnMachine).
	SpaceConversationOnMachine(ctx context.Context, machine string, id string, in *string) (proto.Session, error)
	// TodoJourney is the journey of the to-do todoID, which a topic links (Service.conversationTopicTodoJourney).
	TodoJourney(ctx context.Context, todoID string) (topicprogress.JourneyInput, error)
	// TodoOpen says whether the to-do todoID, which a topic links, is neither merged nor cancelled
	// (Service.conversationTopicTodoOpen).
	TodoOpen(ctx context.Context, todoID string) bool
	// TodoViews are the views of the to-dos the topics link, by id (Service.conversationTopicTodoViews).
	TodoViews(ctx context.Context, topics []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection
	// WithRequestDeviceMemo is ctx with a device list memo of its own, for one request (the root's
	// withRequestDeviceMemo).
	WithRequestDeviceMemo(ctx context.Context) context.Context
}

// LogicalStore is the logical conversation store the Host's history reads take, method for method the root's
// logicalConversationStore (logical_devices.go), so a store the topics hold is one those reads accept. It goes once
// that interface moves to a package both can name.
type LogicalStore interface {
	LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error)
	LogicalConversations(context.Context) ([]db.LogicalConversation, error)
	AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error
	AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error)
	RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error)
	ReleaseConversationLease(context.Context, *db.ConversationLease) error
	CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error)
	BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error
	PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error
	ActivateConversationSegment(context.Context, string, string, string, int64) error
	ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error)
	ObserveConversationSource(context.Context, string, string, string) error
	ObserveConversationRevision(context.Context, string, string, int64) error
	ConversationSegmentClosed(context.Context, string) error
	EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error
	ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error)
	ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error)
	ResolveConversationInput(context.Context, string, string, string, string) error
}

// Component is the topics on a Host, with the state the Service held before the move: the change events waiting to
// be told, the organization's workers, and the model a test may supply.
type Component struct {
	host        Host
	bridge      *memorybridge.Service
	spaceDomain func(context.Context, string) string
	outward     func(context.Context, string, string) bool
	feedbackSem chan struct{}
	// feedbackWG joins the bounded asynchronous topic-close writes in tests;
	// production never waits on it from a request path.
	feedbackWG sync.WaitGroup

	// conversationTopicEvents are the boards' change events, coalesced per conversation (conversation_topics_routes.go).
	conversationTopicEvents conversationTopicNotifications
	// conversationTopicJSON is the topics' model; nil: the configured knowledge model (conversation_topics_worker.go).
	conversationTopicJSON JSONModel
	// conversationTopicWorkers are the organization's jobs, follow-ups and backoffs (conversation_topics_worker.go).
	conversationTopicWorkers ConversationTopicWorkerBook
}

// New is the topics on h, with no job running and no change waiting to be told, as the Service's fields were.
func New(h Host, opts ...BridgeOption) *Component {
	cfg := bridgeConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &Component{
		host:        h,
		bridge:      newMemoryBridge(h, cfg),
		spaceDomain: cfg.spaceDomain,
		outward:     cfg.outwardReader,
		feedbackSem: make(chan struct{}, feedbackConcurrentMost),
	}
}
