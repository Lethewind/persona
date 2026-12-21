package connectorwire

import "time"

// PersistedBatchGrant is one serializable WritePolicy batch approval entry persisted across manager restarts.
type PersistedBatchGrant struct {
	Conversation string    `json:"conversation"`
	Connector    string    `json:"connector"`
	Action       string    `json:"action"`
	Resource     string    `json:"resource"`
	Expires      time.Time `json:"expires"`
	Left         int       `json:"left"`
	Card         string    `json:"card,omitempty"`
}
