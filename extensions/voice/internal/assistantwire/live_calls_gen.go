package assistantwire

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/wireids"
	"time"
)

// LiveCallReport: PUT /api/v1/assistant/live-calls/{id}: the voice extension's report of one of its calls, when it
// starts and every 20 seconds while it lasts. device_id is the credential the call came in on.
type LiveCallReport struct {
	DeviceID  wireids.DeviceID  `json:"device_id"`
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	StartedAt time.Time         `json:"started_at"`
}

// LiveCallReported: the answer to a LiveCallReport. ending: another device asked to end the call (the live_calls
// message says so at once; this is for a reporter that missed it).
type LiveCallReported struct {
	Ending bool `json:"ending,omitempty"`
}
