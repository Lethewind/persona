package assistantwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
)

// MethodOutbox: Outbox → OutboxResult. A manager hands the hub, once it is back, the pushes and the apps' live
// updates it made while the hub was away (docs/operations/hub-restart.md "The manager while the hub is away"), oldest first. An
// older hub answers it unknown_method: the manager then sends them one by one (notify.request, ws.broadcast).
const MethodOutbox = "manager.outbox"

// OutboxMethod binds the outbox batch to the hub's delivery acknowledgment.
var OutboxMethod = buswire.Method[Outbox, OutboxResult]{Name: MethodOutbox}

// Outbox is manager.outbox's params.
type Outbox struct {
	Items []OutboxItem `json:"items"`
}

// OutboxItem is one of them, made At: a push (Notification, as notify.request carries it) or an apps' live update
// (Message, as ws.broadcast carries it). The hub takes each ID once, however often it comes (a manager that did not
// hear the answer sends it again).
type OutboxItem struct {
	ID           string          `json:"id"`
	At           time.Time       `json:"at"`
	Notification *Notification   `json:"notification,omitempty"`
	Message      json.RawMessage `json:"message,omitempty"`
}

// OutboxResult is the per-item acknowledgment for manager.outbox. An older hub omits Notifications, so its absence
// is not evidence that any notification was released.
type OutboxResult struct {
	Done          []string                   `json:"done"`
	Notifications []OutboxNotificationResult `json:"notifications,omitempty"`
}

// OutboxNotificationResult is the final notify.request result for one outbox ID. Result.Unknown is set when a duplicate
// was already accepted but this hub cannot recover the original result.
type OutboxNotificationResult struct {
	ID     NotificationID `json:"id"`
	Result NotifyResult   `json:"result"`
}

// LegacyOutboxNotification converts a one-by-one replay answer. A bare OK from an old hub is explicitly unknown because
// it cannot distinguish an allowed delivery from an already-seen duplicate.
func LegacyOutboxNotification(id string, result NotifyResult) OutboxNotificationResult {
	if !result.Held && !result.Unknown && result.Reason == "" && result.Devices == nil {
		result.Unknown = true
	}
	return OutboxNotificationResult{ID: NotificationID(id), Result: result}
}
