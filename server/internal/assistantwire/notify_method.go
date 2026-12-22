package assistantwire

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/buswire"
)

// NotifyMethod delivers a notification from the assistant to the hub.
var NotifyMethod = buswire.Method[NotifyRequest, NotifyResult]{Name: MethodNotify}

// ReleasedForCopy reports whether this exact notification may be copied independently to chat channels.
// Queued, unknown, held, muted and cooldown outcomes do not release copies; a bare legacy OK may be a replayed hold.
func (r NotifyResult) ReleasedForCopy() bool {
	return r.OK && !r.Held && !r.Queued && !r.Unknown &&
		(r.Reason == "no_device" || r.Reason == "filtered" || r.Reason == "" && r.Devices != nil)
}

// MarshalJSON keeps the key order of the original notify.request reply.
func (r NotifyResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Devices *int   `json:"devices,omitempty"`
		Held    bool   `json:"held,omitempty"`
		Kept    int    `json:"kept,omitempty"`
		OK      bool   `json:"ok"`
		Reason  string `json:"reason,omitempty"`
		Unknown bool   `json:"unknown,omitempty"`
	}{
		Devices: r.Devices,
		Held:    r.Held,
		Kept:    r.Kept,
		OK:      r.OK,
		Reason:  r.Reason,
		Unknown: r.Unknown,
	})
}
