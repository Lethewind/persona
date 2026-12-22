// Package outboxwire describes the private outbox RPC and sealed, local-only snapshot.
// Only Command and View cross the device boundary. Snapshot stays on the PC.
//
//persona:layer contract
package outboxwire

// MessageID is the same client-generated identity from hold through native submission.
type MessageID string

// State uses the same strings in device responses and sealed snapshots.
// Preserve unfamiliar values on read so they cannot become held messages.
type State string

const (
	Held      = "held"
	Unknown   = "unknown"
	Queued    = "queued"
	Consumed  = "consumed"
	Cancelled = "cancelled"
)

func (s State) Valid() bool {
	switch s {
	case Held, Unknown, Queued, Consumed, Cancelled:
		return true
	}
	return false
}

type Command struct {
	Action, Text, Revision string
	ID                     MessageID
}
type Entry struct {
	ID    MessageID `json:"id"`
	State State     `json:"state"`
	Body  string    `json:"body,omitempty"`
	Reply string    `json:"reply,omitempty"`
}
type View struct {
	Session  string  `json:"session"`
	Enabled  bool    `json:"enabled"`
	Revision string  `json:"revision"`
	Full     bool    `json:"full,omitempty"`
	Archived int     `json:"archived,omitempty"`
	Rows     []Entry `json:"rows"`
}

// Snapshot and its nested records preserve the Windows DPAPI payload schema.
type Target struct{ Session, Home, Thread string }
type Message struct {
	ID     MessageID
	Text   string
	State  State
	Digest [32]byte
}
type Snapshot struct {
	Version  int
	Disabled bool
	Revision uint64
	Target   Target
	Rows     []Message
	Retired  map[string]bool `json:",omitempty"`
}
