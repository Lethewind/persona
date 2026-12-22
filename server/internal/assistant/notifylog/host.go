// Package notifylog is the assistant's notifications log: the durable record of what notify_user and the scheduled
// tasks' pushes told the owner (persona_settings assistant.notifications), bounded by count and age, with the
// scheduled runs that have no record of their own merged in, the owner's handled and unhandled state, the hub's late
// word that a push reached no device, and the two routes the apps read and acknowledge it through. It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported methods.
//
//persona:layer application
package notifylog

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is what the notifications log takes from the rest of the assistant: the platform's base and routes, and what
// it asks of the other parts, each in its own words (docs/server/architecture.md "The assistant root package"). The
// root's notifylog_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// NotificationsChanged tells the apps the log changed, so they read it again (notifications_changed).
	NotificationsChanged(ctx context.Context)
	// DeliveryFollowUp does what follows a push of record id that reached no device: the P0 fallback to the chat
	// channel, and the note to the conversation that sent it (the root's push_delivery_followup.go).
	DeliveryFollowUp(ctx context.Context, id assistantwire.NotificationID)
	// DeliveryFollowUpSoon is DeliveryFollowUp off the caller's way.
	DeliveryFollowUpSoon(ctx context.Context, id assistantwire.NotificationID)
	// SessionTodo is the ID of the open to-do conversation session on machine works for.
	SessionTodo(ctx context.Context, machine, session string) (string, bool)
	// MainConversation is the owner's main conversation, which the log calls by that name.
	MainConversation(ctx context.Context) string
	// LockedSchedule is the schedule with its lock held, or an error when it cannot be read; the caller unlocks it.
	LockedSchedule(ctx context.Context) (*schedule.Schedule, error)
}

// Component is the notifications log on a Host, with the state the Service held before the move. The log's lock and
// its records stay the root's (notifylog_wire.go): the root's delivery follow-ups, owner quotes and snapshot read
// take the same lock, the follow-ups mark the records in place, and a test of the to-do lane reads the records there.
// New is handed both.
type Component struct {
	host  Host
	mu    *sync.Mutex
	items *[]assistantwire.NotificationRecord

	loaded                  bool
	ackedRuns               map[string]time.Time
	reopenedRuns            map[string]time.Time
	backgroundSeen          assistantwire.BackgroundSeen
	publishedBackgroundSeen assistantwire.BackgroundSeen
	// claims are deterministic side-effect receipt IDs already attempted in this process; durable records cover restarts.
	claims map[string]bool
	// pendingFailures are push.delivery_failed events that came before their record (pendingDeliveryFailureMaxAge).
	pendingFailures map[string]pendingDeliveryFailure
	// pendingOutbox holds final replay outcomes that arrived before their notification record.
	pendingOutbox map[string]pendingOutboxResult
	outboxDirty   bool // an updated receipt still needs a successful ledger write
	// view is the log as of its last change, for readers that must not wait on mu while a Postgres write holds it
	// (View). nil until the log has been read once.
	view atomic.Pointer[notificationView]
}

// New is the notifications log on h, kept in items under mu, which the Service holds.
func New(h Host, mu *sync.Mutex, items *[]assistantwire.NotificationRecord) *Component {
	return &Component{host: h, mu: mu, items: items}
}
