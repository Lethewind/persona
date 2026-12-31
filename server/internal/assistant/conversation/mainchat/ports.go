package mainchat

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Core is the part of platform.Base the flows use.
type Core interface {
	Store() platform.Store
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
	Hello(ctx context.Context) assistantwire.Hello
	Device(ctx context.Context, id string) (assistantwire.Device, bool)
	Call(ctx context.Context, device, method string, params, out any) error
	Logf(format string, args ...any)
}

// Change is one edit of the selection, decided on the settings as they are when it is saved. An error saves nothing.
type Change func(Profile) (Selection, error)

// Profiles is the settings' side: they store the selection and own the commit.
type Profiles interface {
	// Profile is the settings in force, the last good ones when they cannot be read; Saved has false then.
	Profile(ctx context.Context) Profile
	Saved(ctx context.Context) (Profile, bool)
	// Unread is the error of a flow that needs Saved and has none.
	Unread() error
	// Commit saves a change together with the installation's defaults; Amend saves the change alone.
	Commit(ctx context.Context, change Change) error
	Amend(ctx context.Context, change Change) error
	// CommitArchived is Commit with away's archiving and the rows beside, all in one write or none.
	CommitArchived(ctx context.Context, change Change, away Former, beside map[string]any) error
	// Changed tells the rest of the assistant after a commit.
	Changed(ctx context.Context)
}

// Sessions is what the conversations and the fleet know.
type Sessions interface {
	// Find looks for a conversation on machine preferred, then on the others.
	Find(ctx context.Context, id, preferred string) (machine string, row proto.Session, found bool)
	// Row is the conversation as listed, with the state the manager adds.
	Row(ctx context.Context, machine, id string) (proto.Session, bool)
	// Available is an error for a deleted conversation.
	Available(ctx context.Context, machine, id string) error
	HistoryKnown(ctx context.Context, machine, id string) bool
	// ConfirmedMachine is the machine known to hold the main conversation of a selection, "" when none is.
	ConfirmedMachine(ctx context.Context, selection Selection, assistant string) string
	// ExternalScope reports whether an external model may run the conversation.
	ExternalScope(ctx context.Context, machine, id string) bool
}

// Starter opens a conversation on its machine.
type Starter interface {
	NewSessionID() string
	StartConversationOn(ctx context.Context, p assistantwire.StartParams, main bool) (proto.Session, error)
}

// Reservation is the idle rotation's hold on a conversation's writes.
type Reservation interface {
	// Reserve refuses writes from now on; false when one came since the watch began.
	Reserve() bool
	// End lets writes through again. It can be called more than once.
	End()
}

// Activity is what may still be going on in a conversation besides its row.
type Activity interface {
	// Watch notices writes to id; false when it cannot be watched now.
	Watch(id string) (Reservation, bool)
	Compaction(ref maincompact.Ref) (inFlight bool, lastInput, lastTurnEnd time.Time)
	Queued(id string) int
	InMeetingTurn(machine, id string) bool
	HasPendingInteraction(machine, id string) bool
}

// Archive files a conversation that is not the main one any more.
type Archive interface {
	// Rename titles it as by the user's hand, so autonaming leaves it.
	Rename(machine, id, title string)
	Archive(ctx context.Context, machine, id string) error
	// Archived runs what follows an archiving CommitArchived saved.
	Archived(ctx context.Context, machine, id string)
	WithdrawCards(id string)
}

// Work is what follows the main conversation to the next one: tasks, schedules and remembered approvals.
type Work interface {
	RollingState(ctx context.Context, machine, session string) string
	TasksFollow(ctx context.Context, from, to string)
	FormerTasksFollow(ctx context.Context)
	GrantsMayFollow(ctx context.Context, from, to string) bool
	GrantsFollow(ctx context.Context, from, to string)
}

// Models is the part of models.Component a main conversation's own model needs.
type Models interface {
	LauncherAgent(ctx context.Context, machine, name string) string
	RequestCtxLang(ctx context.Context) i18n.Lang
	ModelPickOf(ctx context.Context, machine, sid string) (models.ModelPick, bool)
	ModelPickRefusal(ctx context.Context, machine, name string, lang i18n.Lang, sending bool) error
	KeepStartPick(ctx context.Context, sess *proto.Session, launcher, model, effort, runtime, channel string, allowEffortOnly bool)
	UpdateModelPick(ctx context.Context, sid string, change func(p models.ModelPick, had bool) (*models.ModelPick, bool)) error
	ExternalPickContext(ctx context.Context, machine, sid string, pick models.ModelPick) (context.Context, error)
	InheritCompactWindowOverrides(ctx context.Context, fromSID, toSID string) error
}
