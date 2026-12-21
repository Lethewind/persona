// Package durablehistory is the manager's durable copy of assistant conversations (docs/assistant/assistant.md
// "Durable assistant history"): the reads it answers from the database instead of the node (pages, single items and
// images, user-input indexes, the handoff), the background stores of what readers fetched from the source, the
// revision-driven sweep that keeps listed conversations stored and copies the quiet ones a computer lists no more
// (quiet.go), the repair of an archived Antigravity generation, and its two routes. It moved out of the assistant root
// package (conversation_history*.go, #7891); the root keeps the loop that runs the sweep, since that loop also runs the
// logical, conversation-switch and machine-fallback sweeps.
//
//persona:layer application
package durablehistory

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what durable history takes from the rest of the assistant: the platform, its routes, and what it reads of
// the fleet's machines, the settings and the logical conversations, in its own words.
type Host interface {
	platform.Base
	platform.Routes

	// ConversationAvailable refuses a conversation that is deleted or protected (conversation_delete.go).
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// Eligible says whether durable history keeps machine's conversation sid, which it has stored nothing of yet: an
	// assistant conversation that is not shadowed, never a coding Agent's merely because its launcher runs assistants.
	// One the machine lists no more is judged by its history scan's row (Quiet).
	Eligible(ctx context.Context, machine string, sid string) bool
	// ListedSession is machine's session sid as it lists it, marked an assistant's by its machine; false when the
	// machine lists none (a read of a logical conversation's physical segment never falls back to the logical row).
	ListedSession(ctx context.Context, machine string, sid string) (proto.Session, bool)
	// ListedSessions are machine's physical sessions, each marked an assistant's by its machine; false when it lists
	// none.
	ListedSessions(ctx context.Context, machine string) ([]proto.Session, bool)
	// LogicalConversation is the logical conversation machine's physical session sid belongs to; nil without one.
	LogicalConversation(ctx context.Context, machine string, sid string) (*db.LogicalConversation, error)
	// ObserveLogical tells the logical conversation machine's session sid belongs to that its history is stored up to
	// end at revision (previous: the generation stored before).
	ObserveLogical(ctx context.Context, machine string, sid string, previous string, history string, end int, revision int64) error
	// PhysicalAliases are the ids machine's conversations are kept under, its own first.
	PhysicalAliases(machine string) []string
	// SameMachine says whether two machine ids name one physical machine.
	SameMachine(a string, b string) bool
	// Shadows says, with the settings as they are now, whether an assistant conversation is shadowed by another.
	Shadows(ctx context.Context) func(machine, sid string) bool
}

// PendingInteractionsFunc enumerates the live fleet interactions for one session. The root supplies it from its
// in-memory fleet mirror so the background fold's O(1) active-card boundary needs no extra database scan. A nil
// function means the component folds with transcript-intrinsic boundaries only (unpaired calls and terminal signals).
type PendingInteractionsFunc func(machine, sid string) []proto.Interaction

// OpenPlanIDsFunc enumerates the task-plan ids still open and awaiting the owner's Start for one session. The root
// supplies it from its plan store/live tasks so the background fold keeps a waiting plan card visible. A nil function
// means no open-plan protection beyond transcript-intrinsic boundaries.
type OpenPlanIDsFunc func(ctx context.Context, machine, sid string) []string

// Option configures a Component at construction.
type Option func(*Component)

// WithPendingInteractions supplies the live fleet interactions used to keep active approval/decision/plan rounds
// visible during background folding.
func WithPendingInteractions(f PendingInteractionsFunc) Option {
	return func(c *Component) { c.pendingInteractions = f }
}

// WithOpenPlanIDs supplies the open task-plan ids used to keep a waiting Start card visible during background folding.
func WithOpenPlanIDs(f OpenPlanIDsFunc) Option {
	return func(c *Component) { c.openPlanIDs = f }
}

// Component is durable conversation history, with its book: what changed, what was read, the probes, the retries and
// the stores in flight; and the manager's origin book as Booked reads it.
type Component struct {
	host                Host
	history             conversationHistoryBook
	booked              conversationhistory.Book[struct{}]
	pendingInteractions PendingInteractionsFunc
	openPlanIDs         OpenPlanIDsFunc
}

// New is durable history on h, with an empty book.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		opt(c)
	}
	return c
}
