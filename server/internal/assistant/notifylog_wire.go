package assistant

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The notifications log's side of the root package (internal/assistant/notifylog): the component on first use, its
// Host, the book the log shares with the follow-ups of a push nobody got (push_delivery_followup.go), the owner quotes
// (notifygate_wire.go) and the snapshot's read (notified_snapshot.go), and the entry the root's writers fill.

// notificationBook is the Service's notifications book (Service.notifs). The log's lock and records are here, not in
// the component, which New is handed them: the root's follow-ups, quotes and snapshot read take the same lock, the
// follow-ups mark records in place, and stale_todo_sweep_test.go (#19908's lane) reads the records.
type notificationBook struct {
	mu           sync.Mutex
	items        []assistantwire.NotificationRecord
	log          atomic.Pointer[notifylog.Component] // the log, made on first use (notifyLog)
	quotesLoaded bool
	ownerQuotes  []consumedOwnerQuote
	followups    notifylog.FollowupBook
	deliveryWG   sync.WaitGroup
	warmMu       sync.Mutex
	warmCh       chan struct{} // closed when the read that fills the log's view is over; nil when none is under way
}

// notifyLog is the Service's notifications log (internal/assistant/notifylog). A Service gets it at its first use, a
// Service a test builds as a literal too, on the book's lock and records.
func (s *Service) notifyLog() *notifylog.Component {
	if c := s.notifs.log.Load(); c != nil {
		return c
	}
	s.notifs.log.CompareAndSwap(nil, notifylog.New(notifylogHost{s, s, s}, &s.notifs.mu, &s.notifs.items))
	return s.notifs.log.Load()
}

// notificationEntry is a notification as the root's writers know it; recordNotification writes it to the log.
type notificationEntry struct {
	id                   string
	pushID               assistantwire.PushID
	pushLevel            string
	kind                 assistantwire.NotificationKind
	source               string
	title                string
	body                 string
	at                   time.Time
	machineID            string
	sessionID            string
	conversationTitle    string
	todoID               string
	taskID               string
	taskTitle            string
	runID                string
	runStatus            assistantwire.NotificationRunStatus
	space                string
	spaceKnown           bool // space was told, not guessed: "" is then the main space (notified_snapshot.go)
	held                 bool
	heldReason           string
	deliverySuppressWake bool
	// deliveryFailed: the hub's push request itself failed, so nobody was told (deliveryReason says why).
	deliveryFailed bool
	deliveryReason string
	// needsOwner: a scheduled task's turn that asks the owner something, was cut off or is blocked; it starts unhandled
	// like a failed run (notifylog's startingAck).
	needsOwner bool
}

// recordNotification appends a notify_user or scheduled-task push record to the durable log and broadcasts an update.
func (s *Service) recordNotification(ctx context.Context, in notificationEntry) {
	s.notifyLog().Record(ctx, assistantwire.NotificationRecord{
		ID: assistantwire.NotificationID(in.id), Kind: in.kind, Source: in.source, Title: in.title, Body: in.body, At: in.at,
		MachineID: wireids.MachineID(in.machineID), SessionID: wireids.SessionID(in.sessionID),
		ConversationTitle: in.conversationTitle, TodoID: wireids.TodoID(in.todoID),
		TaskID: assistantwire.ScheduledTaskID(in.taskID), TaskTitle: in.taskTitle,
		RunID: assistantwire.ScheduleRunID(in.runID), RunStatus: in.runStatus, Space: in.space, SpaceKnown: in.spaceKnown,
		Held: in.held, HeldReason: in.heldReason, PushID: in.pushID, PushLevel: in.pushLevel,
		DeliverySuppressWake: in.deliverySuppressWake, DeliveryFailed: in.deliveryFailed, DeliveryReason: in.deliveryReason,
	}, in.needsOwner)
}

func (s *Service) maybeExternalReceipt(ctx context.Context, machine, session string, turnStart time.Time, running, attentionSuppressed bool) {
	if running {
		return
	}
	st, ok := s.store().(outboundreceipt.Store)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	records, err := st.Interactions(ctx, machine, session, 100)
	if err != nil {
		return
	}
	ids := outboundreceipt.InteractionIDs(records)
	sends, err := st.SentAsUsersForInteractions(ctx, ids, time.Now().Add(-outboundreceipt.ReceiptLookback))
	if err != nil {
		return
	}
	var continued map[string]bool
	if outboundreceipt.HasBefore(records, s.born) {
		var page struct {
			Items []proto.Item `json:"items"`
		}
		if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 4}, &page); err == nil {
			continued = outboundreceipt.ContinuationIDs(page.Items, turnStart)
		}
	}
	receipts := outboundreceipt.SelectAll(records, sends, s.born, turnStart, continued, func(id string) bool {
		return s.notifyLog().ClaimOnce(ctx, id)
	})
	if len(receipts) == 0 {
		return
	}
	space, spaceKnown := s.selfSpace(ctx, session)
	for _, receipt := range receipts {
		s.sendExternalReceipt(ctx, machine, session, space, spaceKnown, attentionSuppressed, receipt)
	}
}

func (s *Service) sendExternalReceipt(ctx context.Context, machine, session, space string, spaceKnown, attentionSuppressed bool, receipt outboundreceipt.Receipt) {
	title, body := outboundreceipt.Text(s.botLang(ctx), receipt.Code, receipt.Title, receipt.Body)
	level, id := outboundreceipt.Level(receipt.Code, attentionSuppressed), string(receipt.ID)
	res, err := s.pushResult(withCard(ctx, cardExternalReceipt), Notification{ID: id, Subtitle: "Persona", DeviceID: machine,
		SessionID: session, Title: title, Body: body, Level: level, RelatedKey: id, Track: space,
		GateClass: assistantwire.PushGateSubscribed})
	entry := notificationEntry{id: id, kind: assistantwire.NotificationKindNotifyUser, source: cardExternalReceipt,
		title: title, body: body, pushLevel: level, machineID: machine, sessionID: session, space: space, spaceKnown: spaceKnown,
		deliverySuppressWake: true}
	if err != nil {
		entry.deliveryFailed, entry.deliveryReason = true, err.Error()
		s.recordNotification(ctx, entry)
		s.logf("assistant: external receipt push failed: %v", err)
		if level == assistantwire.LevelP0 {
			s.dispatchDeliveryFailureFollowupAsync(ctx, receipt.ID)
		} else if !attentionSuppressed {
			_ = s.channelsCopiedFor(id, machine, session, title, body)
		}
		return
	}
	if !pushgrade.SuppressesCopies(res) {
		if err := s.promoteSupervision(session); err != nil {
			s.logf("assistant: external receipt promote: %v", err)
		}
		s.channelsCopiedFor(id, machine, session, title, body)
	}
	entry.held, entry.heldReason = res.Held, res.Reason
	s.recordNotification(ctx, entry)
}

// notifylogHost is the notifications log's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type notifylogHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ notifylog.Host = notifylogHost{}

// NotificationsChanged sends through s, not h.s: hub's TestBroadcastTypes reads the root's sends by that receiver.
func (h notifylogHost) NotificationsChanged(ctx context.Context) {
	s := h.s
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
}

func (h notifylogHost) DeliveryFollowUp(ctx context.Context, id assistantwire.NotificationID) {
	h.s.processNotificationDeliveryFailure(ctx, id)
}

func (h notifylogHost) DeliveryFollowUpSoon(ctx context.Context, id assistantwire.NotificationID) {
	h.s.dispatchDeliveryFailureFollowupAsync(ctx, id)
}

func (h notifylogHost) SessionTodo(ctx context.Context, machine, session string) (string, bool) {
	t, ok := h.s.todoOfSession(ctx, machine, session)
	return t.ID, ok
}

func (h notifylogHost) MainConversation(ctx context.Context) string { return h.s.settings(ctx).Main }

func (h notifylogHost) LockedSchedule(ctx context.Context) (*schedule.Schedule, error) {
	return h.s.schedule().LockedSchedule(ctx)
}
