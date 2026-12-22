// Package dispatchwaitwire holds the data shapes shared by the hub assembly and the dispatchwait state machine.
// It is a contract package: types, JSON tags and stable string codes only; all transitions and hashing live in
// dispatchwait.
//
//persona:layer contract
package dispatchwaitwire

import "time"

// Typed identifiers keep the contract's ID fields from being bare strings, per the wire-type baseline. They are
// opaque and serialise as JSON strings.
type (
	// TodoID identifies the supervised to-do the wait belongs to.
	TodoID string
	// WaitID is the stable digest identity of one registration.
	WaitID string
	// AttemptID identifies the execution attempt the wait was registered for.
	AttemptID string
	// EventID is the stable identity of one external observation/callback.
	EventID string
	// TaskID identifies a background task completion source.
	TaskID string
)

// Condition kinds the hub may register. They name trusted adapters only; no shell command or arbitrary URL.
const (
	KindPR         = "pr"
	KindCI         = "ci"
	KindDeploy     = "deploy"
	KindBatch      = "batch"
	KindBackground = "background_task"
)

// Triggers compare an observation with the registration baseline.
const (
	TriggerChanged = "changed"
	TriggerMatch   = "match"
)

// Outcomes are the durable record states. Only Hit carries a wake; timeout, cancel and supersede never wake.
const (
	OutcomeOpen       = ""
	OutcomeHit        = "hit"
	OutcomeTimeout    = "timeout"
	OutcomeCancelled  = "cancelled"
	OutcomeSuperseded = "superseded"
)

// Guidance and result codes the hub renders.
const (
	CodeWaiting         = "waiting"
	CodeAlreadyWaiting  = "already_waiting"
	CodeSatisfied       = "satisfied"
	CodeRejected        = "rejected"
	CodeStaleGeneration = "stale_generation"
	CodeStaleRevision   = "stale_revision"
)

// Condition is the trusted reference to one external condition.
type Condition struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	Trigger   string `json:"trigger"`
	// Target is the literal value match requires; ignored for changed.
	Target string `json:"target,omitempty"`
}

// RegisterRequest is the contract boundary the hub assembly passes to Register.
type RegisterRequest struct {
	TodoID         TodoID    `json:"todo_id"`
	Revision       string    `json:"revision"`
	ActionKey      string    `json:"action_key"`
	AttemptID      AttemptID `json:"attempt_id,omitempty"`
	Generation     int       `json:"generation"`
	Condition      Condition `json:"condition"`
	BaselineCursor string    `json:"baseline_cursor,omitempty"`
	// BaselineValue is the trusted value observed at registration time.
	BaselineValue string    `json:"baseline_value,omitempty"`
	Deadline      time.Time `json:"deadline"`
	Now           time.Time `json:"-"`
}

// RegisterResult is the outcome of an atomic registration attempt.
type RegisterResult struct {
	WaitID     WaitID  `json:"wait_id"`
	Key        string  `json:"key"`
	Generation int     `json:"generation"`
	State      string  `json:"state"`
	Code       string  `json:"code"`
	Wake       *Wake   `json:"wake,omitempty"`
	Record     *Record `json:"record,omitempty"`
}

// Observation is one trusted read of a condition.
type Observation struct {
	Condition Condition `json:"condition"`
	Cursor    string    `json:"cursor,omitempty"`
	Value     string    `json:"value"`
	// Changed is the adapter's own changed judgement; the state machine recomputes from baseline.
	Changed bool      `json:"changed,omitempty"`
	ReadAt  time.Time `json:"read_at"`
}

// Event is a callback, completion notification or sweep check delivered to Resume.
type Event struct {
	TodoID        TodoID      `json:"todo_id"`
	WaitID        WaitID      `json:"wait_id,omitempty"`
	Key           string      `json:"key,omitempty"`
	Revision      string      `json:"revision,omitempty"`
	ActionKey     string      `json:"action_key,omitempty"`
	Generation    int         `json:"generation"`
	SourceEventID EventID     `json:"source_event_id,omitempty"`
	Observation   Observation `json:"observation"`
	Now           time.Time   `json:"-"`
}

// Wake is the single authorization to resume a worker.
type Wake struct {
	Key     string    `json:"key"`
	WaitID  WaitID    `json:"wait_id"`
	EventID EventID   `json:"event_id"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
}

// ResumeResult reports whether one Resume call produced the single wake.
type ResumeResult struct {
	WaitID    WaitID  `json:"wait_id"`
	Key       string  `json:"key"`
	Woke      bool    `json:"woke"`
	Outcome   string  `json:"outcome"`
	EventID   EventID `json:"event_id,omitempty"`
	Duplicate bool    `json:"duplicate,omitempty"`
}

// Record is the durable wait state the hub store persists atomically.
type Record struct {
	WaitID         WaitID    `json:"wait_id"`
	Key            string    `json:"key"`
	TodoID         TodoID    `json:"todo_id"`
	Revision       string    `json:"revision"`
	ActionKey      string    `json:"action_key"`
	AttemptID      AttemptID `json:"attempt_id,omitempty"`
	Generation     int       `json:"generation"`
	Condition      Condition `json:"condition"`
	BaselineCursor string    `json:"baseline_cursor,omitempty"`
	BaselineValue  string    `json:"baseline_value,omitempty"`
	Cursor         string    `json:"cursor,omitempty"`
	Deadline       time.Time `json:"deadline"`
	Outcome        string    `json:"outcome"`
	WakeEventID    EventID   `json:"wake_event_id,omitempty"`
	WakeAt         time.Time `json:"wake_at,omitempty"`
	RegisteredAt   time.Time `json:"registered_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	LastFault      string    `json:"last_fault,omitempty"`
	ConsumedEvents []EventID `json:"consumed_events,omitempty"`
}

// KeyMaterial is the stable identity input.
type KeyMaterial struct {
	TodoID     TodoID
	Revision   string
	ActionKey  string
	Generation int
	Condition  Condition
	Baseline   string
}

// BackgroundCompletion is the hub-side fact a background task completion registry reports.
type BackgroundCompletion struct {
	TaskID        TaskID
	TodoID        TodoID
	Generation    int
	SourceEventID EventID
	State         string
	Cursor        string
}
