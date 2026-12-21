package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// notificationRoutes are the assistant's unified notification log routes: full-access clients
// read durable notify_user and scheduled-task push records and mark them handled or unhandled.
var notificationRoutes = []string{
	"GET /api/v1/assistant/notifications",
	"POST /api/v1/assistant/notifications/{id}/ack",
}

func init() { Routes = append(Routes, notificationRoutes...) }

// NotificationsChangedEventType names the WebSocket event telling clients to reload the notification timeline.
type NotificationsChangedEventType string

// EventNotificationsChanged is broadcast over ws.broadcast whenever a notification is recorded or acknowledged.
const EventNotificationsChanged NotificationsChangedEventType = "assistant_notifications"

// NotificationsChangedEvent tells full-access clients that the assistant notification log changed.
type NotificationsChangedEvent struct {
	Type NotificationsChangedEventType `json:"type"`
}

// NotificationID identifies one notification record in the unified assistant notification log.
type NotificationID string

// PushID identifies one logical alert push row in hub_push_sent.
type PushID string

// PushGateClass classifies why a notification is allowed to ring the phone when push grading is off
// (the default "only ring what needs the owner" policy). Unknown values from newer peers keep their
// raw string and report Valid() == false.
type PushGateClass string

const (
	PushGateDecision   PushGateClass = "decision"   // owner decision card (card ledger 1-6, ask_user, needs_user, escalated)
	PushGateSubscribed PushGateClass = "subscribed" // owner-subscribed alert/reminder (card ledger 7, scheduled/watch task, verified owner_quote)
	PushGateUrgent     PushGateClass = "urgent"     // explicit P0 urgency after track push_cap
	PushGateSilent     PushGateClass = "silent"     // non-decision, non-subscribed, non-P0: keep off phone, record in App notification list
)

// Valid reports whether c is a known push decision-rights gate class.
func (c PushGateClass) Valid() bool {
	switch c {
	case PushGateDecision, PushGateSubscribed, PushGateUrgent, PushGateSilent:
		return true
	default:
		return false
	}
}

// DefaultPushGradingEffective is the built-in policy and the compatibility fallback for hubs without PushGradingSnapshot.
func DefaultPushGradingEffective() PushGradingEffective {
	return PushGradingEffective{
		Enabled:    true,
		Actions:    PushGradingActions{P0: PushGradingActionPush, P1: PushGradingActionHold, P2: PushGradingActionSilence},
		NotifyUser: PushGradingNotifyUser{Main: LevelP1, Others: LevelP1},
		By: map[string]string{
			"notify_user.main": "default", "notify_user.others": "default", "notify_user.others_max": "default",
		},
	}
}

func normalizePushGradingLevel(level string) string {
	switch level {
	case LevelP0, LevelP2:
		return level
	default:
		return LevelP1
	}
}

func pushGradingLevelRank(level string) int {
	switch level {
	case LevelP0:
		return 0
	case LevelP2:
		return 2
	default:
		return 1
	}
}

// ApplyPushGradingNotifyUserLevel derives the effective level for notify_user and phone_notify. A level explicitly
// supplied by the caller keeps precedence; level-less subscribed alerts default to P0 unless the owner explicitly
// overrode the applicable notify_user field. Non-main alerts still obey others_max.
func ApplyPushGradingNotifyUserLevel(cfg PushGradingEffective, attnActive, isMain bool, explicitLevel, derivedLevel string, gateClass PushGateClass) string {
	if !cfg.Enabled {
		// An attention mode keeps only the built-in rule when grading is disabled: owner-subscribed/requested alerts
		// default to P0, unrequested alerts to P1, and configuration overrides stay disabled.
		if !attnActive {
			return derivedLevel
		}
		if explicitLevel == "" {
			if gateClass == PushGateSubscribed {
				return LevelP0
			}
			return LevelP1
		}
		return derivedLevel
	}
	level := derivedLevel
	if explicitLevel == "" {
		field := "notify_user.others"
		cfgLevel := cfg.NotifyUser.Others
		if isMain {
			field = "notify_user.main"
			cfgLevel = cfg.NotifyUser.Main
		}
		by := cfg.By[field]
		if gateClass == PushGateSubscribed && (by == "" || by == "default") {
			level = LevelP0
		} else {
			level = normalizePushGradingLevel(cfgLevel)
		}
	}
	if !isMain && cfg.NotifyUser.OthersMax != "" {
		maxLevel := normalizePushGradingLevel(cfg.NotifyUser.OthersMax)
		if pushGradingLevelRank(level) < pushGradingLevelRank(maxLevel) {
			level = maxLevel
		}
	}
	return level
}

// PushGradingActionForLevel returns the configured action for level. Unknown internal values fail closed as hold.
func PushGradingActionForLevel(cfg PushGradingEffective, level string) PushGradingAction {
	action := cfg.Actions.P1
	switch normalizePushGradingLevel(level) {
	case LevelP0:
		action = cfg.Actions.P0
	case LevelP2:
		action = cfg.Actions.P2
	}
	switch action {
	case PushGradingActionPush, PushGradingActionHold, PushGradingActionSilence:
		return action
	default:
		return PushGradingActionHold
	}
}

// ExternalReceipt is one deterministic terminal outcome for an owner-resolved outward-write approval.
type ExternalReceipt struct {
	ID    NotificationID `json:"id"`
	Code  string         `json:"code"`
	Title string         `json:"title"`
	Body  string         `json:"body"`
}

// PhoneNotifyDecisionInput is the service-independent part of a phone_notify gate decision.
// CappedLevel is the post-track-cap level; when non-empty it remains explicit against owner level overrides.
type PhoneNotifyDecisionInput struct {
	Effective   PushGradingEffective
	Base        PushGradingEffective
	Attention   Attention
	GateClass   PushGateClass
	CappedLevel string
	HeldReason  string
	Track       string
	MachineID   wireids.MachineID
	SessionID   wireids.SessionID
	IsMain      bool
}

// PhoneNotifyDecision is the pure phone_notify outcome. Hush is authoritative and meaningful only when Allow is true.
type PhoneNotifyDecision struct {
	Allow      bool
	HeldReason string
	Level      string
	Hush       bool
}

// DecidePhoneNotify applies base and effective levels, attention verdicts, and configured grading actions.
func DecidePhoneNotify(in PhoneNotifyDecisionInput) PhoneNotifyDecision {
	derivedLevel := in.CappedLevel
	if derivedLevel == "" {
		derivedLevel = LevelP1
	}
	baseLevel := ApplyPushGradingNotifyUserLevel(in.Base, in.Attention.Active(), in.IsMain, in.CappedLevel, derivedLevel, in.GateClass)
	effectiveLevel := ApplyPushGradingNotifyUserLevel(in.Effective, in.Attention.Active(), in.IsMain, in.CappedLevel, derivedLevel, in.GateClass)
	out := PhoneNotifyDecision{Level: effectiveLevel}

	hush := false
	if in.Attention.Active() {
		push := AttentionPush{Level: baseLevel, Track: in.Track, MachineID: string(in.MachineID), SessionID: string(in.SessionID)}
		baseVerdict := DecideAttention(in.Attention, push)
		if baseVerdict.Hold {
			out.HeldReason = baseVerdict.Reason
			return out
		}
		push.Level = effectiveLevel
		verdict := DecideAttention(in.Attention, push)
		if verdict.Hold {
			out.HeldReason = verdict.Reason
			return out
		}
		hush = baseVerdict.Hush || verdict.Hush
	}
	if !in.Effective.Enabled {
		if in.GateClass == PushGateSilent {
			out.HeldReason = in.HeldReason
			return out
		}
		out.Allow, out.Hush = true, hush
		return out
	}

	switch PushGradingActionForLevel(in.Effective, effectiveLevel) {
	case PushGradingActionPush:
		out.Allow, out.Hush = true, hush
	case PushGradingActionSilence:
		out.HeldReason = AttentionReasonSilent
	default:
		out.HeldReason = "ln_p1_held"
		if in.HeldReason == PushHeldDecisionGateQuoteUnverified || in.HeldReason == PushHeldDecisionGateQuoteUsed {
			out.HeldReason = in.HeldReason
		}
	}
	return out
}

// Held reasons recorded when the default decision-rights gate keeps a push off the phone (push grading off).
const (
	PushHeldDecisionGate                = "decision_gate_not_owner_action"
	PushHeldDecisionGateQuoteUnverified = "decision_gate_quote_unverified"
	PushHeldDecisionGateQuoteUsed       = "decision_gate_quote_used"
)

// PushDeliveryOutcome classifies an asynchronous APNs/relay push delivery outcome reported by the hub.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type PushDeliveryOutcome string

const (
	PushDeliveryOutcomePending  PushDeliveryOutcome = "pending"
	PushDeliveryOutcomeAccepted PushDeliveryOutcome = "accepted"
	PushDeliveryOutcomeRefused  PushDeliveryOutcome = "refused"
	PushDeliveryOutcomeUnknown  PushDeliveryOutcome = "unknown"
)

// Valid reports whether o is a known push delivery outcome.
func (o PushDeliveryOutcome) Valid() bool {
	switch o {
	case PushDeliveryOutcomePending, PushDeliveryOutcomeAccepted, PushDeliveryOutcomeRefused, PushDeliveryOutcomeUnknown:
		return true
	default:
		return false
	}
}

// PushFallbackStatus classifies the outcome of an automatic fallback delivery (such as a P0 Feishu bot DM)
// triggered after zero devices accepted a push. Unknown values keep their raw string and report Valid() == false.
type PushFallbackStatus string

const (
	PushFallbackSent          PushFallbackStatus = "sent"
	PushFallbackFailed        PushFallbackStatus = "failed"
	PushFallbackNotConfigured PushFallbackStatus = "not_configured"
)

// Valid reports whether s is a known push fallback status.
func (s PushFallbackStatus) Valid() bool {
	switch s {
	case PushFallbackSent, PushFallbackFailed, PushFallbackNotConfigured:
		return true
	default:
		return false
	}
}

// PushDeliveryFailed is push.delivery_failed's params: sent asynchronously by the hub to the originating manager when
// every targeted APNs/relay device for an alert push finished refused or unknown and no live WebSocket or Web Push
// delivery took it.
type PushDeliveryFailed struct {
	PushID         PushID              `json:"push_id"`
	NotificationID NotificationID      `json:"notification_id,omitempty"`
	RelatedKey     string              `json:"related_key,omitempty"`
	Level          string              `json:"level,omitempty"`
	Title          string              `json:"title,omitempty"`
	Body           string              `json:"body,omitempty"`
	Outcome        PushDeliveryOutcome `json:"outcome"`
	Reason         string              `json:"reason,omitempty"`
	RefusedCount   int                 `json:"refused_count,omitempty"`
	UnknownCount   int                 `json:"unknown_count,omitempty"`
}

// ScheduledTaskID identifies a scheduled routine or one-off task.
type ScheduledTaskID string

// ScheduleRunID identifies one recorded execution of a scheduled task.
type ScheduleRunID string

// NotificationKind classifies a persisted assistant notification record. Unknown values from newer peers keep
// their raw string and report Valid() == false.
type NotificationKind string

const (
	NotificationKindNotifyUser  NotificationKind = "notify_user"
	NotificationKindRoutinePush NotificationKind = "routine_push"
)

// Valid reports whether k is a known notification kind.
func (k NotificationKind) Valid() bool {
	switch k {
	case NotificationKindNotifyUser, NotificationKindRoutinePush:
		return true
	default:
		return false
	}
}

// NotificationRunStatus classifies the execution status of a scheduled run attached to a notification record.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type NotificationRunStatus string

const (
	NotificationRunStatusOK      NotificationRunStatus = "ok"
	NotificationRunStatusFailed  NotificationRunStatus = "failed"
	NotificationRunStatusSkipped NotificationRunStatus = "skipped"
)

// Valid reports whether s is a known notification run status.
func (s NotificationRunStatus) Valid() bool {
	switch s {
	case NotificationRunStatusOK, NotificationRunStatusFailed, NotificationRunStatusSkipped:
		return true
	default:
		return false
	}
}

// NotificationAckState classifies whether a notification record has been handled by the user.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type NotificationAckState string

const (
	NotificationAckUnhandled NotificationAckState = "unhandled"
	NotificationAckHandled   NotificationAckState = "handled"
)

// Valid reports whether s is a known notification acknowledgment state.
func (s NotificationAckState) Valid() bool {
	switch s {
	case NotificationAckUnhandled, NotificationAckHandled:
		return true
	default:
		return false
	}
}

// NotificationAck holds a notification's acknowledgment state and the UTC timestamp when it was handled.
type NotificationAck struct {
	State NotificationAckState `json:"state"`
	At    time.Time            `json:"at,omitzero"`
}

// Handled reports whether the notification has been acknowledged as handled.
func (a NotificationAck) Handled() bool {
	return a.State == NotificationAckHandled
}

// UnhandledNotificationAck returns the unhandled acknowledgment state.
func UnhandledNotificationAck() NotificationAck {
	return NotificationAck{State: NotificationAckUnhandled}
}

// HandledNotificationAck returns the handled acknowledgment state stamped at at (UTC).
func HandledNotificationAck(at time.Time) NotificationAck {
	return NotificationAck{State: NotificationAckHandled, At: at.UTC()}
}

// NotificationRecord is one persisted notify_user or scheduled-task push record returned by
// GET /api/v1/assistant/notifications.
type NotificationRecord struct {
	ID                   NotificationID        `json:"id"`
	Kind                 NotificationKind      `json:"kind"`
	Source               string                `json:"source,omitempty"`
	Title                string                `json:"title"`
	Body                 string                `json:"body,omitempty"`
	At                   time.Time             `json:"at"`
	MachineID            wireids.MachineID     `json:"machine_id,omitempty"`
	SessionID            wireids.SessionID     `json:"session_id,omitempty"`
	ConversationTitle    string                `json:"conversation_title,omitempty"`
	TodoID               wireids.TodoID        `json:"todo_id,omitempty"`
	TaskID               ScheduledTaskID       `json:"task_id,omitempty"`
	TaskTitle            string                `json:"task_title,omitempty"`
	RunID                ScheduleRunID         `json:"run_id,omitempty"`
	RunStatus            NotificationRunStatus `json:"run_status,omitempty"`
	Space                string                `json:"space,omitempty"`
	SpaceKnown           bool                  `json:"space_known,omitempty"` // Space was resolved when written: "" then is the main space
	Held                 bool                  `json:"held,omitempty"`
	HeldReason           string                `json:"held_reason,omitempty"`
	PushID               PushID                `json:"push_id,omitempty"`
	PushLevel            string                `json:"push_level,omitempty"`
	DeliveryFailed       bool                  `json:"delivery_failed,omitempty"`
	DeliveryOutcome      PushDeliveryOutcome   `json:"delivery_outcome,omitempty"`
	DeliveryReason       string                `json:"delivery_reason,omitempty"`
	DeliveryFollowupSent bool                  `json:"delivery_followup_sent,omitempty"`
	DeliverySuppressWake bool                  `json:"delivery_suppress_wake,omitempty"`
	FallbackChannel      string                `json:"fallback_channel,omitempty"`
	FallbackStatus       PushFallbackStatus    `json:"fallback_status,omitempty"`
	FallbackReason       string                `json:"fallback_reason,omitempty"`
	Ack                  NotificationAck       `json:"ack"`
}

// NotificationsResponse answers GET /api/v1/assistant/notifications, newest first.
type NotificationsResponse struct {
	Notifications         []NotificationRecord `json:"notifications"`
	BackgroundSeen        *BackgroundSeen      `json:"background_seen,omitempty"`
	UnhandledCount        int                  `json:"unhandled_count,omitempty"`
	UnhandledRoutineCount *int                 `json:"unhandled_routine_count,omitempty"`
	ScheduleIncomplete    bool                 `json:"schedule_incomplete,omitempty"`
	// HandledRunIDs names failed runs already authoritatively handled when a prioritized
	// routine page is truncated so clients never synthesize stale fallback cards for them.
	HandledRunIDs []ScheduleRunID `json:"handled_run_ids,omitempty"`
	// HandledRunIDsComplete is true on surface=routines when schedule state was read completely,
	// so clients can distinguish an empty HandledRunIDs list from an older hub that omits it.
	HandledRunIDsComplete bool `json:"handled_run_ids_complete,omitempty"`
}

// NotificationAckRequest is the optional body of POST /api/v1/assistant/notifications/{id}/ack.
// Omitting State (or sending an empty string) defaults to NotificationAckHandled.
type NotificationAckRequest struct {
	State NotificationAckState `json:"state,omitempty"`
}

// NotificationAckResponse answers POST /api/v1/assistant/notifications/{id}/ack.
type NotificationAckResponse struct {
	Notification NotificationRecord `json:"notification"`
}
