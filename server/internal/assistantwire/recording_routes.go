package assistantwire

import (
	"slices"

	"github.com/nwverse/persona/server/internal/extwire"
)

// RecordingAudioSocketRoute is the phone's live audio WebSocket. It is a socket route and a business route the
// recording module may serve once it declares the method and path.
const RecordingAudioSocketRoute = "GET /api/v1/recordings/{id}/audio"

// recordingBusinessRoutes are the recording module's own app API (the phone's sync, meeting and photo writes).
// The knowledge base's stored-media reads are not here: CoreReservedRecordingReadRoutes keeps them in Core.
var recordingBusinessRoutes = []string{
	// The phone's recordings (kb_recordings.go there, docs/protocol/protocol.md "Recording sync").
	"PUT /api/v1/recordings/{id}",
	"DELETE /api/v1/recordings/{id}",
	"GET /api/v1/recordings",
	"POST /api/v1/recordings/{id}/minutes",
	"POST /api/v1/recordings/{id}/minutes/todos",
	// The owner's name from the web (#8877).
	"PUT /api/v1/recordings/{id}/title",
	// All-day recordings' appends (kb_day.go there, #4741).
	"POST /api/v1/recordings/{id}/segments",
	// Attending a meeting (meeting_live.go there, docs/assistant/meeting-minutes.md "Attending a meeting").
	"POST /api/v1/recordings/{id}/live",
	"GET /api/v1/recordings/{id}/live",
	"POST /api/v1/recordings/{id}/ask",
	// The meeting conversation (meeting_room.go there, docs/assistant/meeting-minutes.md "Meeting conversation (#3862)").
	"PUT /api/v1/recordings/{id}/private",
	"POST /api/v1/recordings/{id}/just-me",
	"POST /api/v1/recordings/{id}/followup",
	// A meeting handed to an Agent after it (meeting_handoff.go there, #8852).
	"POST /api/v1/recordings/{id}/handoff",
	// Its photo writes (the read-only GETs are the knowledge base's own, kb_recordings.go).
	"POST /api/v1/recordings/{id}/photos",
	"DELETE /api/v1/recordings/{id}/photos/{n}",
	// Hub transcription's gap uploads (meeting_transcribe.go there, "Phase 5: hub transcription"); its audio socket
	// is RecordingAudioSocketRoute.
	"PUT /api/v1/recordings/{id}/audio",
}

// MigratableRecordingRoutes are the recording business routes an extension may take over by declaring the same
// method and path. They never include the knowledge base's reserved history reads.
var MigratableRecordingRoutes = slices.Concat(
	recordingBusinessRoutes,
	recordingAudioRoutes,
	recordingSpeakerRoutes,
	recordingStopRoutes,
	[]string{RecordingAudioSocketRoute},
)

// MigratableRecordingRoute says whether a request is one of the recording module's transferable routes.
func MigratableRecordingRoute(method, path string) bool {
	return extwire.MatchRoutePatterns(MigratableRecordingRoutes, method, path)
}
