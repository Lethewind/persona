package pushgrade

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DeliverOwnerAccepted records the outcome of one accepted-work notice. It reports whether to keep the separate
// conclusion card off chat as well: only a final, unsuppressed Hub answer permits external copies.
func DeliverOwnerAccepted(ctx context.Context, n assistantwire.Notification, todoID, source string, spaceKnown bool,
	push func(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error),
	record func(context.Context, assistantwire.NotificationRecord, bool),
	copies func(string, string, string, string), notify func(context.Context, string, string, string)) (keepOffChat bool) {
	n = ownerAcceptedNotification(n, todoID)
	if n.RelatedKey == "" {
		return true
	}
	res, err := push(ctx, n)
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	record(recordCtx, ownerAcceptedRecord(n, todoID, source, spaceKnown, res, err), false)
	if err != nil {
		notify(recordCtx, n.DeviceID, n.SessionID, MissedRequestFailed)
		return true
	}
	keepOffChat = res.Queued || SuppressesCopies(res)
	if !keepOffChat {
		copies(n.DeviceID, n.SessionID, n.Title, n.Body)
	}
	notify(recordCtx, n.DeviceID, n.SessionID, Missed(res))
	return keepOffChat
}

func ownerAcceptedNotification(n assistantwire.Notification, todoID string) assistantwire.Notification {
	// This is routine work news, not a notify_user call exempt from the usual quiet-hours gate.
	n.Asked, n.RelatedKey = false, ""
	if todoID = strings.TrimSpace(todoID); todoID != "" {
		n.RelatedKey = "owner-accepted:" + todoID
	}
	return n
}

func ownerAcceptedRecord(n assistantwire.Notification, todoID, source string, spaceKnown bool, res assistantwire.NotifyResult, err error) assistantwire.NotificationRecord {
	rec := assistantwire.NotificationRecord{
		ID: assistantwire.NotificationID(n.ID), Kind: assistantwire.NotificationKindNotifyUser, Source: source,
		Title: n.Title, Body: n.Body, MachineID: wireids.MachineID(n.DeviceID), SessionID: wireids.SessionID(n.SessionID),
		TodoID: wireids.TodoID(todoID), Space: n.Track, SpaceKnown: spaceKnown, Held: res.Held, HeldReason: res.Reason, PushLevel: n.Level,
	}
	if err != nil {
		rec.DeliveryFailed, rec.DeliveryReason = true, err.Error()
	}
	return rec
}
