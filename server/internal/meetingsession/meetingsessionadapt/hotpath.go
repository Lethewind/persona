package meetingsessionadapt

import (
	"github.com/nwverse/persona/server/internal/meetingsession"
)

// The session-row status strings are the node protocol's wire values (the proto.Session status constants). The
// adapter is the one place those raw strings enter the core stop-status vocabulary.
const (
	sessionStatusDone        = "done"
	sessionStatusIdle        = "idle"
	sessionStatusInterrupted = "interrupted"
	sessionStatusOffline     = "offline"
)

// StopStatusFromSessionStatus maps a node session row status to the core stop status. Only the four terminal
// statuses the previous turn book accepted end a turn; every other status is "not a stop".
func StopStatusFromSessionStatus(status string) meetingsession.StopStatus {
	switch status {
	case sessionStatusDone:
		return meetingsession.StopStatusDone()
	case sessionStatusIdle:
		return meetingsession.StopStatusIdle()
	case sessionStatusInterrupted:
		return meetingsession.StopStatusInterrupted()
	case sessionStatusOffline:
		return meetingsession.StopStatusOffline()
	default:
		return meetingsession.StopStatusOther()
	}
}
