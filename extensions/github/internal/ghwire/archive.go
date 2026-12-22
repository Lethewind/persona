package ghwire

import "time"

// ArchiveBatch is one thread and the messages following its committed cursor.
type ArchiveBatch struct {
	Chat     ArchiveChat
	Messages []ArchiveMessage
}

type ChatID string
type ArchiveMessageID string
type SenderID string

type ArchiveChat struct {
	ID                 ChatID
	Name               string
	Kind               ArchiveChatKind
	State              ThreadState
	SourceURL          string
	UpdatedAt, StateAt time.Time
}

type ArchiveMessage struct {
	ID         ArchiveMessageID
	SenderID   SenderID
	SenderName string
	Type       ArchiveMessageType
	Text       string
	Mine       bool
	At         time.Time
}

// ArchiveCursor is the connector's cursor: the updated_at reached, and per thread the time its messages are archived up to.
type ArchiveCursor struct {
	Since    time.Time            `json:"since"`
	Threads  map[string]time.Time `json:"threads,omitempty"`
	Boundary map[string]bool      `json:"boundary,omitempty"`
	Scan     *ArchiveBoundaryScan `json:"scan,omitempty"`
	Partial  *ArchivePartial      `json:"partial,omitempty"`
	// States: per thread that ended, the state the chat was last sent with (archive_state.go; none: open), forgotten
	// with Threads. Rechecked: the threads a cursor from before states knew were queued once in Recheck, for one read
	// each.
	States    map[string]ThreadState `json:"states,omitempty"`
	Rechecked bool                   `json:"rechecked,omitempty"`
	Recheck   []string               `json:"recheck,omitempty"`
}

type ArchivePartial struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	At     time.Time `json:"at"`
}

// ArchiveBoundaryScan is a bounded checkpoint of two complete search generations and the subsequent reads.
// It stores identities, not issue bodies, so a quota pause or restart can resume without trusting page order.
type ArchiveBoundaryScan struct {
	At          time.Time       `json:"at"`
	Generation  int             `json:"generation"`
	Page        int             `json:"page"`
	Total       int             `json:"total"`
	First       map[string]bool `json:"first,omitempty"`
	Current     map[string]bool `json:"current,omitempty"`
	Ready       map[string]bool `json:"ready,omitempty"`
	Validated   bool            `json:"validated,omitempty"`
	ProcessPage int             `json:"process_page,omitempty"`
	NoRoom      int             `json:"no_room,omitempty"`
	Epoch       uint64          `json:"epoch,omitempty"`
}
