package assistantwire

import (
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
)

const coreKBRecordingDeleteRoute = "DELETE /api/v1/kb/recordings/{id}"

// coreRecordingMediaPaths are stored photos and shared meeting artifacts the knowledge base answers even with the
// recording module off (assistant/knowledge/kb_recording_media.go). ServeMux lets GET handlers answer HEAD too, but
// the delegation matcher matches methods exactly, so the reserved table names both.
var coreRecordingMediaPaths = []string{
	"/api/v1/recordings/{id}/photos",
	"/api/v1/recordings/{id}/photos/{n}",
	"/api/v1/recordings/{id}/artifacts",
	"/api/v1/recordings/{id}/artifacts/{n}",
}

func coreRecordingMediaRoutes(method string) []string {
	routes := make([]string, 0, len(coreRecordingMediaPaths))
	for _, path := range coreRecordingMediaPaths {
		routes = append(routes, method+" "+path)
	}
	return routes
}

var coreRecordingMediaGET = coreRecordingMediaRoutes(http.MethodGet)
var coreRecordingMediaHEAD = coreRecordingMediaRoutes(http.MethodHead)

// kbRecordingRoutes are the knowledge base's own routes for a stored recording (the assistant's
// kb_recording_routes.go): they answer with or without the recording module.
var kbRecordingRoutes = slices.Concat([]string{coreKBRecordingDeleteRoute}, coreRecordingMediaGET)

// CoreReservedRecordingReadRoutes stay with Core no matter what an extension declares under /recordings. The KB
// delete is reserved with them: it removes the stored knowledge record, not the module's phone recording.
var CoreReservedRecordingReadRoutes = slices.Concat(
	[]string{coreKBRecordingDeleteRoute},
	coreRecordingMediaGET,
	coreRecordingMediaHEAD,
)

// CoreReservedRecordingRoute says whether a request is one of the knowledge base's permanent recording routes.
func CoreReservedRecordingRoute(method, path string) bool {
	// Every reserved route is below a recordings segment; keep this guard cheap for unrelated Hub traffic.
	if !strings.Contains(path, "/recordings/") {
		return false
	}
	return extwire.MatchRoutePatterns(CoreReservedRecordingReadRoutes, method, path)
}

// recordingAudioRoutes are all-day audio staging's upload switch and finished-part seal, served by the recording
// module (day_audio_upload.go, meeting_audio.go there).
var recordingAudioRoutes = []string{
	"PUT /api/v1/recordings/day-audio-upload",
	"POST /api/v1/recordings/{id}/audio/complete",
}

func init() {
	Routes = append(Routes, kbRecordingRoutes...)
	Routes = append(Routes, recordingAudioRoutes...)
}
