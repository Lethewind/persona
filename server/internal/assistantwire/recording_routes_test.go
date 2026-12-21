package assistantwire

import (
	"slices"
	"strings"
	"testing"
)

func TestRecordingDelegationTablesAreDisjoint(t *testing.T) {
	reserved := map[string]bool{}
	for _, route := range CoreReservedRecordingReadRoutes {
		reserved[route] = true
	}
	for _, route := range MigratableRecordingRoutes {
		if reserved[route] {
			t.Fatalf("migratable route is Core-reserved: %s", route)
		}
	}

	// Equal template strings are not enough: exercise a concrete path for every entry so a wildcard that covers a
	// reserved path cannot slip through either.
	for _, route := range CoreReservedRecordingReadRoutes {
		method, path := recordingRouteExample(route)
		if MigratableRecordingRoute(method, path) {
			t.Errorf("reserved %s %s also matches the migratable table", method, path)
		}
	}
	for _, route := range MigratableRecordingRoutes {
		method, path := recordingRouteExample(route)
		if CoreReservedRecordingRoute(method, path) {
			t.Errorf("migratable %s %s also matches the Core-reserved table", method, path)
		}
	}
}

func TestRecordingRouteTablesCoverTheCutover(t *testing.T) {
	for _, path := range coreRecordingMediaPaths {
		for _, method := range []string{"GET", "HEAD"} {
			want := method + " " + path
			if !slices.Contains(CoreReservedRecordingReadRoutes, want) {
				t.Errorf("CoreReservedRecordingReadRoutes missing %q", want)
			}
		}
	}
	if !slices.Contains(CoreReservedRecordingReadRoutes, "DELETE /api/v1/kb/recordings/{id}") {
		t.Fatal("the KB recording delete must stay in Core")
	}
	for _, want := range []string{
		"PUT /api/v1/recordings/{id}",
		"DELETE /api/v1/recordings/{id}",
		"GET /api/v1/recordings",
		"POST /api/v1/recordings/{id}/minutes",
		"POST /api/v1/recordings/{id}/photos",
		"DELETE /api/v1/recordings/{id}/photos/{n}",
		"POST /api/v1/recordings/{id}/stop",
		"POST /api/v1/recordings/{id}/keep",
		"PUT /api/v1/recordings/{id}/attendance",
		"POST /api/v1/recordings/{id}/speakers",
		"PUT /api/v1/recordings/{id}/speakers/turns",
		"PUT /api/v1/recordings/day-audio-upload",
		"POST /api/v1/recordings/{id}/audio/complete",
		"PUT /api/v1/recordings/{id}/audio",
		RecordingAudioSocketRoute,
	} {
		if !slices.Contains(MigratableRecordingRoutes, want) {
			t.Errorf("MigratableRecordingRoutes missing %q", want)
		}
	}
	if !MigratableRecordingRoute("GET", "/api/v1/recordings/r1/audio") {
		t.Fatal("the audio socket must be migratable")
	}
	if MigratableRecordingRoute("HEAD", "/api/v1/recordings/r1/audio") {
		t.Fatal("GET audio must not silently permit HEAD")
	}
}

func recordingRouteExample(route string) (method, path string) {
	method, path, _ = strings.Cut(route, " ")
	path = strings.ReplaceAll(path, "{id}", "r1")
	path = strings.ReplaceAll(path, "{n}", "2")
	return method, path
}
