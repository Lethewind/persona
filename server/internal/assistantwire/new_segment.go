package assistantwire

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/wireids"
)

func init() { Routes = append(Routes, "POST /api/v1/assistant/conversations/{id}/new-segment") }

// SegmentOperationID identifies one explicit rotation and its retries.
type SegmentOperationID string

// SegmentCarry is the owner's choice for an explicit rotation. Only legacy
// switches may omit it. An unknown value must never enable a handoff.
type SegmentCarry string

const (
	SegmentCarryUnset     SegmentCarry = ""
	SegmentCarryReference SegmentCarry = "reference"
	SegmentCarrySummary   SegmentCarry = "summary"
	SegmentCarryNone      SegmentCarry = "none"
	SegmentCarryUnknown   SegmentCarry = "unknown"
)

// Valid reports whether the owner chose a supported carry mode.
func (c SegmentCarry) Valid() bool {
	return c == SegmentCarryReference || c == SegmentCarrySummary || c == SegmentCarryNone
}

// MarshalJSON prevents an invalid internal mode from entering a durable request.
func (c SegmentCarry) MarshalJSON() ([]byte, error) {
	if !c.Valid() {
		return nil, errors.New("invalid segment carry mode")
	}
	return json.Marshal(string(c))
}

// UnmarshalJSON rejects malformed or unsupported modes before preparation.
// An omitted field on an older switch leaves the zero value untouched.
func (c *SegmentCarry) UnmarshalJSON(data []byte) error {
	*c = SegmentCarryUnknown
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if !SegmentCarry(value).Valid() {
		return errors.New("invalid segment carry mode")
	}
	*c = SegmentCarry(value)
	return nil
}

// NewSegmentRequest starts one idempotent rotation on the conversation's current execution.
type NewSegmentRequest struct {
	MachineID     wireids.MachineID  `json:"machine_id"`
	OperationID   SegmentOperationID `json:"operation_id"`
	ExpectedEpoch int64              `json:"expected_epoch"`
	Carry         SegmentCarry       `json:"carry"`
}
