package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// CapabilityDaemonAlertWake: the manager accepts a restricted local daemon alert over node.sock
// (conversation.daemon_alert), validates its explicit supervisor target and queues a non-push observed-event wake.
// The capability is advertised in manager.hello; an older manager or node answers as unavailable and the CLI exits 4.
const CapabilityDaemonAlertWake = "daemon_alert_wake"

// MethodConversationDaemonAlert is the node.sock and manager RPC method for `personad daemon-alert`.
const MethodConversationDaemonAlert = "conversation.daemon_alert"

// DaemonAlertTool marks a daemon alert in relayMsg.Tool and relayState.Queue. It is deliberately distinct from
// extensionEventTool: a daemon alert is not an extension event and must not take the extension's report-turn push path.
const DaemonAlertTool = "daemon_alert"

// DaemonAlertStatus is the outcome of a conversation.daemon_alert request.
type DaemonAlertStatus string

const (
	DaemonAlertDelivered    DaemonAlertStatus = "delivered"
	DaemonAlertQueued       DaemonAlertStatus = "queued"
	DaemonAlertReplaced     DaemonAlertStatus = "replaced"
	DaemonAlertDeduplicated DaemonAlertStatus = "deduplicated"
	DaemonAlertInvalid      DaemonAlertStatus = "invalid"
	DaemonAlertRateLimited  DaemonAlertStatus = "rate_limited"
	DaemonAlertFailed       DaemonAlertStatus = "failed"
	DaemonAlertUnavailable  DaemonAlertStatus = "unavailable"
)

// DaemonAlertSeverity is the alert's escalation level. The CLI accepts warning (the default) and critical.
type DaemonAlertSeverity string

const (
	DaemonAlertWarning  DaemonAlertSeverity = "warning"
	DaemonAlertCritical DaemonAlertSeverity = "critical"
)

// DaemonAlertRequest is `personad daemon-alert`'s input over node.sock. Every field except the identity, key and title
// is optional. Body and State are untrusted observation data, never prompt instructions.
type DaemonAlertRequest struct {
	ConversationID wireids.ConversationID `json:"conversation_id"`
	Key            string                 `json:"key"`
	Title          string                 `json:"title"`
	Severity       string                 `json:"severity,omitempty"`
	Source         string                 `json:"source,omitempty"`
	Body           string                 `json:"body,omitempty"`
	State          string                 `json:"state,omitempty"`
}

// DaemonAlertReply is the node's answer to a conversation.daemon_alert request.
type DaemonAlertReply struct {
	Status         DaemonAlertStatus      `json:"status"`
	Code           string                 `json:"code,omitempty"`
	Reason         string                 `json:"error,omitempty"`
	ConversationID wireids.ConversationID `json:"conversation_id,omitempty"`
	QueuedCount    int                    `json:"queued_count,omitempty"`
	RetryAfter     int                    `json:"retry_after,omitempty"`
	Deduplicated   bool                   `json:"deduplicated,omitempty"`
}

// Valid reports whether s is a known daemon-alert reply status.
func (s DaemonAlertStatus) Valid() bool {
	switch s {
	case DaemonAlertDelivered, DaemonAlertQueued, DaemonAlertReplaced, DaemonAlertDeduplicated,
		DaemonAlertInvalid, DaemonAlertRateLimited, DaemonAlertFailed, DaemonAlertUnavailable:
		return true
	default:
		return false
	}
}

// Kept reports whether the status means the alert reached or remains in the conversation's delivery path.
func (s DaemonAlertStatus) Kept() bool {
	switch s {
	case DaemonAlertDelivered, DaemonAlertQueued, DaemonAlertReplaced, DaemonAlertDeduplicated:
		return true
	default:
		return false
	}
}

// DaemonAlertObservation is a validated local alert. Its free-text fields are untrusted observation data.
type DaemonAlertObservation struct {
	ConversationID wireids.ConversationID
	Key            string
	Title          string
	Severity       string
	Source         string
	Body           string
	State          string
}

// DaemonAlertTarget is the manager's read-only destination facts plus the profile settings for one request.
type DaemonAlertTarget struct {
	ID      wireids.ConversationID
	Machine wireids.MachineID
	MainID  wireids.ConversationID
	Allowed []string

	Found               bool
	Assistant           bool
	Pane                bool
	Deleted             bool
	Archived            bool
	Guest               bool
	Background          bool
	Room                bool
	Aside               bool
	Outside             bool
	PlaceholderInactive bool
	Space               bool
	SpaceKnown          bool
	DirectionSupervisor bool
}

// DaemonAlertMessage is the rendered observation handed to the relay adapter.
type DaemonAlertMessage struct {
	Source      string
	SourceTitle string
	Key         string
	Title       string
	Body        string
	State       string
	Severity    string
	Text        string
}

// DaemonAlertDelivery is the relay adapter's accepted outcome.
type DaemonAlertDelivery struct {
	Status      DaemonAlertStatus
	QueuedCount int
}

// DaemonAlertRejection is a bounded refusal; RetryAfter is seconds for rate limiting.
type DaemonAlertRejection struct {
	Status     DaemonAlertStatus
	Code       string
	Reason     string
	RetryAfter int
}

// DaemonAlertQueueEntry is the policy projection of one queued alert. Index is its position in the full relay queue.
type DaemonAlertQueueEntry struct {
	Index    int
	Source   string
	Key      string
	Tried    bool
	Head     bool
	Draining bool
}

// DaemonAlertQueueDecision is the replacement/cap decision for one incoming alert.
type DaemonAlertQueueDecision struct {
	ReplaceIndex int
	Count        int
	Full         bool
}
