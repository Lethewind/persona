package wire

import "time"

// DayAudioMeta is the host-owned staging state for one all-day recording's
// audio chunks. It is the transport shape returned by the private KB bridge.
type DayAudioMeta struct {
	Until          time.Time `json:"until,omitzero"`
	UploadComplete bool      `json:"upload_complete"`
	SealedAt       time.Time `json:"sealed_at,omitzero"`
}

// DayAudioSealResult contains the spans held for client acknowledgement and
// the staging metadata after an idempotent seal.
type DayAudioSealResult struct {
	Held    [][2]float64 `json:"held"`
	Meta    DayAudioMeta `json:"meta"`
	Changed bool         `json:"changed"`
}
