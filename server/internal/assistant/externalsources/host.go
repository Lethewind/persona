// Package externalsources is the assistant's external sources (docs/protocol/protocol.md "External source
// bindings"): the bindings that route an external source (a Lark chat, a mail folder, a GitHub repository) to a to-do,
// a direction or a watch, and the policies that say how its new items reach the owner, with their routes, the main
// conversation's external_sources_read and external_sources_write tools and the write's durable approval; and the
// watch rules, with the watch_source tool and the plain-language routes the apps manage them through. It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported names. The Inbox's
// delivery of a watch's matches stays in the root (inbox_external_watch.go).
//
//persona:layer application
package externalsources

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the external sources take from the rest of the assistant: the platform's base and the request's
// language, and what they ask of the other parts, each the root Service's member it names, narrowed to the values the
// external sources read (docs/server/architecture.md "The assistant root package"). kernel/assembly/externalsources.go
// implements it.
type Host interface {
	platform.Base
	platform.Request

	// AuditFleetAutonomy is Service.auditFleetAutonomy: a change the fleet's autonomy makes without a card, recorded
	// with what restores it (2 uses).
	AuditFleetAutonomy(ctx context.Context, machine string, session string, toolName string, op string, setting string, summary string, before json.RawMessage, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error
	// CardWait is how long a change's approval card waits for the user before it expires (3 uses).
	CardWait() time.Duration
	// Direction is the direction id in the direction book: its name, whether the book has it, and whether the book
	// could be read (2 uses).
	Direction(ctx context.Context, id string) (name string, exists, loaded bool)
	// DispatchScheduleGuard is Service.dispatchScheduleGuard (1 uses).
	DispatchScheduleGuard(ctx context.Context, machine string, self string) error
	// EnsureTodosLoaded is Service.ensureTodosLoaded (1 uses).
	EnsureTodosLoaded(ctx context.Context) error
	// InternalFleetAutonomyCallerOK is Service.internalFleetAutonomyCallerOK (2 uses).
	InternalFleetAutonomyCallerOK(ctx context.Context, machine string, session string) bool
	// IsGuest is Service.isGuest (2 uses).
	IsGuest(ctx context.Context, machine string, session string) bool
	// IsPageRoutineConversation is Service.isPageRoutineConversation (2 uses).
	IsPageRoutineConversation(ctx context.Context, machine string, session string) bool
	// KnownSpace is Service.knownSpace: the space a conversation works in (1 uses).
	KnownSpace(ctx context.Context, self string) (string, error)
	// Leaders are the directions the saved settings name; false when the settings could not be read (1 uses).
	Leaders(ctx context.Context) ([]string, bool)
	// MainOn says whether session on machine is the main conversation, on the machine the saved settings route it to
	// (1 uses).
	MainOn(ctx context.Context, machine string, session string) bool
	// OwnerTurnTexts are the words of the latest turn of (machine, session) that the owner verifiably sent (#21455)
	// (1 uses).
	OwnerTurnTexts(ctx context.Context, machine string, session string) ([]string, bool)
	// TodoTitle is the title of to-do id as it is now; false when there is no such to-do (2 uses).
	TodoTitle(id string) (string, bool)
	// TodosChanged is Service.todosChanged (1 uses).
	TodosChanged(ctx context.Context)
	// ToolsNamed are the MCP tools of these names, in the tool language (2 uses).
	ToolsNamed(ctx context.Context, names ...string) []proto.Tool
	// TrackTitle is the title of the registered track slug, archived or not; false when there is none (1 uses).
	TrackTitle(ctx context.Context, slug string) (string, bool)
	// WaitPreparedCard is Service.waitPreparedCard: an approval card, and what approving it applies (3 uses).
	WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error)
	// WatchesChanged tells the apps that the watch rules changed (7 uses).
	WatchesChanged(ctx context.Context)
}

// Component is the external sources on a Host. It holds no state of its own: the bindings, the policies and the watch
// rules are the store's.
type Component struct {
	host                       Host
	onSendFact                 func(connectorwire.SentAsUser, int64)
	isLeaderCaller             func(context.Context, string, string) bool
	sourceRequiresChosenSender func(source string) bool
}

// New is the external sources on h.
func New(h Host) *Component { return &Component{host: h} }

// WithSendFactNotifier registers an async post-settlement send fact observer.
func (c *Component) WithSendFactNotifier(fn func(connectorwire.SentAsUser, int64)) *Component {
	c.onSendFact = fn
	return c
}

// WithLeaderCaller registers a predicate identifying direction leaders permitted to call external_sources_read.
func (c *Component) WithLeaderCaller(fn func(context.Context, string, string) bool) *Component {
	c.isLeaderCaller = fn
	return c
}

// WithSourceSenderIdentity registers the source rule that says automatic replies must wait for a chosen sender.
func (c *Component) WithSourceSenderIdentity(fn func(source string) bool) *Component {
	c.sourceRequiresChosenSender = fn
	return c
}

func (c *Component) requiresChosenSender(source string) bool {
	return c.sourceRequiresChosenSender != nil && c.sourceRequiresChosenSender(source)
}

func (c *Component) notifySendFact(row connectorwire.SentAsUser, settledSeq int64) {
	if c == nil || c.onSendFact == nil {
		return
	}
	c.onSendFact(row, settledSeq)
}
