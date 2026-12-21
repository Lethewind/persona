package assistantwire

import (
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// RouteAssistantNotificationsSeen is the HTTP route for advancing the owner's monotonic seen watermark on a
// detached background surface (Main Chat background activity or Scheduled tasks updates). Registered from its
// own file so bus.go's central Routes literal takes no new name (TestCentralListsTakeNoNewName).
const RouteAssistantNotificationsSeen = "POST /api/v1/assistant/notifications/seen"

func init() { Routes = append(Routes, RouteAssistantNotificationsSeen) }

// BackgroundSeenSurface identifies which detached background surface's read watermark is being advanced.
// Unknown values from newer peers keep their raw string and report Valid() == false.
type BackgroundSeenSurface string

const (
	BackgroundSeenSurfaceMain     BackgroundSeenSurface = "main"
	BackgroundSeenSurfaceRoutines BackgroundSeenSurface = "routines"
)

// Valid reports whether s is a known detached background surface.
func (s BackgroundSeenSurface) Valid() bool {
	switch s {
	case BackgroundSeenSurfaceMain, BackgroundSeenSurfaceRoutines:
		return true
	default:
		return false
	}
}

// BackgroundSeen carries the server-persisted monotonic read watermarks for detached background activity across
// devices. MainSeenBySession scopes Main Chat watermarks per conversation so switching Main Chat never marks
// historical activity in another conversation as seen. Advancing a watermark never mutates or deletes transcript items.
type BackgroundSeen struct {
	MainSeenAt        time.Time                       `json:"main_seen_at,omitzero"`
	MainSeenBySession map[wireids.SessionID]time.Time `json:"main_seen_by_session,omitempty"`
	RoutinesSeenAt    time.Time                       `json:"routines_seen_at,omitzero"`
}

// Empty reports whether no surface has a persisted watermark yet.
func (b BackgroundSeen) Empty() bool {
	return b.MainSeenAt.IsZero() && len(b.MainSeenBySession) == 0 && b.RoutinesSeenAt.IsZero()
}

// Clone returns a deep copy of b safe for immutable snapshot publication.
func (b BackgroundSeen) Clone() BackgroundSeen {
	out := b
	if len(b.MainSeenBySession) > 0 {
		out.MainSeenBySession = maps.Clone(b.MainSeenBySession)
	} else {
		out.MainSeenBySession = nil
	}
	return out
}

// BackgroundSeenRequest is the JSON body accepted by POST /api/v1/assistant/notifications/seen.
type BackgroundSeenRequest struct {
	Surface    BackgroundSeenSurface `json:"surface"`
	SessionID  wireids.SessionID     `json:"session_id,omitempty"`
	ObservedAt time.Time             `json:"observed_at"`
}

// BackgroundSeenResponse is the JSON body returned by POST /api/v1/assistant/notifications/seen.
type BackgroundSeenResponse struct {
	BackgroundSeen BackgroundSeen `json:"background_seen"`
	Changed        bool           `json:"changed"`
}
