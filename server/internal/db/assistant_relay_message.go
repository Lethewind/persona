package db

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RelayMessage is the JSON payload of a queued relay in assistant.relay and
// assistant_relay_later. The assistant owns
// the payload types for quoted requests and chat replies.
type RelayMessage[Request, Reply any] struct {
	// OnceID preserves a relay's delivery identity when its queued text is refreshed
	OnceID string `json:"once_id,omitempty"`
	// The admission identity stays with the delivery even if an untried relay moves to another conversation.
	TodoDeliveryID string `json:"todo_delivery_id,omitempty"`
	// Signals is the structured JSON content of a queued supervision message. It stays comparable with the relay and lets
	Signals   string    `json:"signals,omitempty"`
	From      string    `json:"from"`
	FromTitle string    `json:"from_title"`
	Tool      string    `json:"tool"`
	Text      string    `json:"text"`
	Hop       int       `json:"hop"`
	At        time.Time `json:"at"`
	// Withdrawn marks a supervision message whose remaining text must not be sent or retried. A send already in flight
	Withdrawn bool `json:"withdrawn,omitempty"`
	// DoubtedAt preserves an unresolved send's start even if the queued text is withdrawn (#5732).
	DoubtedAt time.Time `json:"doubted_at,omitzero"`
	// State is a task notice's state (quiet.go: done | needs | interrupted | failed) or an extension event's severity
	State string `json:"state,omitempty"`
	// ReportKind describes a reporting conversation's Agent report without
	ReportKind string `json:"report_kind,omitempty"`
	// Key and Title are an extension event's key and title (extension_event.go; From is the extension's id and FromTitle
	Key   string `json:"key,omitempty"`
	Title string `json:"title,omitempty"`
	// Card identifies the card behind a quiet task's needs notice or a standalone permission relay.
	Card          string    `json:"card,omitempty"`
	CardCreatedAt time.Time `json:"card_created_at,omitzero"` // exact card occurrence; zero never closes a current card
	// CardRouted ties a digest card to its current ladder rung.
	CardRouted  bool `json:"card_routed,omitempty"`
	CardRetried bool `json:"card_retried,omitempty"`
	// CardQuestion and CardAnswer carry the owner's original question and
	CardQuestion string `json:"card_question,omitempty"`
	CardAnswer   string `json:"card_answer,omitempty"`
	// Internal marks a message meant only for the assistant, such as a card-ledger report or a card routed away
	Internal bool `json:"internal,omitempty"`
	// Urgent: a supervision message with a signal that waits on a decision (relay_drain.go). A version that does
	Urgent bool `json:"urgent,omitempty"`
	// Interject: this supervision message contains a validated decision_reply for a pending round; the node may bring
	// it into a running assistant turn and move foreground work to the background. It is never persisted in the relay queue.
	Interject          bool `json:"interject,omitempty"`
	InterruptAttempted bool `json:"interrupt_attempted,omitempty"` // steer_timeout: retry must not press Esc twice (#33624 R2-Q6)
	// QueuedAt and Depth are when it was first queued and how long the queue was with it then (the queue wait,
	QueuedAt time.Time `json:"queued_at,omitzero"`
	Depth    int       `json:"depth,omitempty"`
	// DecisionAt is when it began to wait on a decision, where that is later than QueuedAt: it took the place of a
	DecisionAt time.Time `json:"decision_at,omitzero"`
	// Owner: what the owner themselves just did, their answer on the card of a question asked without waiting
	Owner bool `json:"owner,omitempty"`
	// Private renews Just me when the message is actually dispatched, including
	Private bool `json:"private,omitempty"`
	// Continuation marks a detached approval's one-time retry instruction. Its
	Continuation bool `json:"continuation,omitempty"`
	// ContinuationDigest binds that instruction to the exact journal occurrence,
	ContinuationDigest string `json:"continuation_digest,omitempty"`
	// ApprovalResultMarker travels beside Text so old journal results and the
	ApprovalResultMarker string `json:"approval_result_marker,omitempty"`
	// Answer: it answers a request the receiver sent (hopLocked, #7391), so it starts no exchange of its own: what
	Answer bool `json:"answer,omitempty"`
	// Due: past the relay rate it waits for the window (relayAdmit, #10400) and goes in no sooner than this, once.
	Due time.Time `json:"due,omitzero"`
	// TriedAt is the start of the earliest try that may have gone in. Save it before sending from the queue.
	TriedAt      time.Time `json:"tried_at,omitzero"`
	Looks        int       `json:"looks,omitempty"`
	LookAfter    time.Time `json:"look_after,omitzero"`
	ConfirmFails int       `json:"confirm_fails,omitempty"`
	// DeliveryQueued records that the logical input queue or runtime accepted this exact send for later execution.
	DeliveryQueued bool `json:"delivery_queued,omitempty"`
	// ReviewRefusal retains a terminal refusal while its task receipt cannot
	// be written. A drain retries only the ledger write, never the send.
	ReviewRefusal assistantwire.TaskResultState `json:"review_refusal,omitempty"`
	// Quote: the owner's message the sender carried (conversation_send / conversation_new quote), as the hub verified
	Quote *Request `json:"quote,omitempty"`
	// Chat: what a chat_reply tells (chat_reply.go, #10777), so a later batch of the same chat merges into it. A version
	Chat *Reply `json:"chat,omitempty"`
	// Handover: the hand-over of the owner's words this conversation_send is, and Answers: the one it answers
	Handover string `json:"handover,omitempty"`
	Answers  string `json:"answers,omitempty"`
	// DeferredWake marks a message in relayState.Later held back by the per-sender wake cap (conversation_fanout.go, #14352). NoWake marks an explicit wake: false silent send, skipped by keptwatch/relay_kept; older versions ignore it and see zero LookBy.
	DeferredWake bool `json:"deferred_wake,omitempty"`
	NoWake       bool `json:"no_wake,omitempty"`
	// WakeAt is the wake_by deadline in the payload JSONB (zero = fanout-cap slot); no migration needed.
	WakeAt time.Time `json:"wake_at,omitzero"`
	// LookBy/LookByTold track 24h unread notices for watched kept sends (keptwatch, #22428); older versions drop them.
	LookBy     time.Time `json:"look_by,omitzero"`
	LookByTold bool      `json:"look_by_told,omitempty"`
	// Priority carries an optional conversation_send urgency ("urgent" | "p0") when Settings.UrgentRelay is enabled.
	Priority string `json:"priority,omitempty"`
	// QueueAlerted records that a one-shot queue-wait timeout reminder was already sent to msg.From.
	QueueAlerted   bool                `json:"queue_alerted,omitempty"`
	FoldCount      int                 `json:"fold_count,omitempty"` // folded quiet unconfirmed notices (#33163)
	WakeReason     string              `json:"wake_reason,omitempty"`
	CoalescedCount int                 `json:"coalesced_count,omitempty"`
	ContentTaint   *proto.ContentTaint `json:"content_taint,omitzero"`
	// LaterID belongs to the dedicated persistence row and is never serialized into relay state.
	LaterID int64 `json:"-"`
}
