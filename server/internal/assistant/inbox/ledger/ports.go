package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Core is the store, the clock, the user's language and the log. Store is asked each time: it is nil without a
// database, and one that is no Rows keeps the items in memory only.
type Core interface {
	Store() platform.Store
	Now() time.Time
	Lang() i18n.Lang
	Logf(format string, args ...any)
}

// Rows is the database's inbox (table inbox_items). It keeps the done items for KeepHistory; the book holds
// the open ones and those done within ForgetAfter.
type Rows = inboxreconcile.InboxStore

// receiptRows is a store that keeps what arrived for the routes in the same transaction as the items.
type receiptRows interface {
	SaveExternalInboxItems(context.Context, []db.InboxRow, []assistantwire.ExternalInboxEvent, time.Time) error
}

// Flows are the flows around the book, for what they keep beside its items. Account and Forgotten run under the
// items' lock: they read or clear their own records and decide nothing.
type Flows interface {
	// LoadBeside reads what the flows keep in the settings; false when the database could not be read.
	LoadBeside(ctx context.Context) bool
	// Configure takes the settings the stored items are read with. It runs once they were read, before they are taken in.
	Configure(ctx context.Context)
	// Handoffs reads where the user's main conversations are and tells the book (RetitleHandoffs).
	Handoffs(ctx context.Context)
	// ItemsLoaded runs once everything is taken in, before anyone may use the book.
	ItemsLoaded(ctx context.Context)
	// Account is the one the sources are asked with unless an item names its own.
	Account() int
	Forgotten(id string)
	// RuleVisibility resolves the extension-rule visibility snapshot from the hub configuration. It runs after a rule
	// change is stored and before the affected items are re-judged; false when the configuration could not be read.
	RuleVisibility(ctx context.Context, hasExtensionRules bool) (inboxcontext.RuleVisSnapshot, bool)
}

// After is told what a save committed. It runs without any lock of the book.
type After interface {
	// Changed announces changed items: those stored, or none when only something around them changed.
	Changed(ctx context.Context, items []assistantwire.InboxChangedItem)
	Filed(ctx context.Context, update feed.FilingUpdate)
	// Arrived says that what came in for the routes is stored.
	Arrived()
	// Stop interrupts the conversations whose items were filed.
	Stop(ctx context.Context, conversations []inboxautoagent.HardBrakeTarget)
	// Resume says that a filing gave back a conversation's place.
	Resume(ctx context.Context)
	// Deliver sends an item's conversation the notes it is owed.
	Deliver(ctx context.Context, r Ref)
	// Counter is who tells how many items need the user, on the connection there is now.
	Counter() Counter
}

// Counter counts the items that need the user and tells it.
type Counter interface{ Tell() }

// Machines answers whether two machine ids name the same computer, applying the hub's device identity. The root
// supplies it because device ownership is a flow fact the ledger must not name.
type Machines interface {
	SameMachine(a, b string) bool
}

// SourceNamer gives the configured display name of a source. The root keeps the source registry.
type SourceNamer interface {
	SourceName(source string) string
}

// ThreadTargets normalizes a stored generic connector thread to the conversation target it names. The root owns the
// outbound thread grammar; the ledger only compares the normalized target.
type ThreadTargets interface {
	MessageTarget(source, thread string) (string, bool)
}

// Titles knows how the conversations an item can be handed to are titled now. The book keeps it under its lock.
type Titles interface {
	Update(roots [][2]string, logical []db.LogicalConversation, logicalOK bool, lang i18n.Lang, sameMachine func(a, b string) bool) bool
	NormalizeTitle(kind, machine, session string, title *string) bool
}

// ErrUnread: what the store keeps could not be read. The next caller tries again.
var ErrUnread = errors.New("the stored inbox could not be read")

// ErrNoItem: the book holds no item of that id.
var ErrNoItem = i18n.ErrEnglish("inbox-errors.no_item")

// ErrNotPersisted: a rule was kept but the items it should change could not all be stored; a retry is idempotent.
var ErrNotPersisted = i18n.ErrEnglish("inbox-errors.save_failed")

// ErrNoPolicy: a policy id named no policy.
var ErrNoPolicy = i18n.ErrEnglish("inbox-errors.no_policy")
