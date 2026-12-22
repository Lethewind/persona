package assistantwire

import (
	"net/http"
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

func TestLiteralRecordingRoutesAndExactDelegation(t *testing.T) {
	got := slices.Clone(literalRecordingRoutes)
	slices.Sort(got)
	want := []string{
		"GET /api/v1/recordings",
		"PUT /api/v1/recordings/day-audio-upload",
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("literal recording routes = %v, want %v", got, want)
	}

	const dayAudio = "/api/v1/recordings/day-audio-upload"
	for _, tc := range []struct {
		name   string
		routes []string
		method string
		path   string
		want   bool
	}{
		{"wildcard cannot take a literal", []string{"PUT /{id}"}, http.MethodPut, dayAudio, false},
		{"encoded wildcard cannot bypass literal priority", []string{"PUT /{id}"}, http.MethodPut, "/api/v1/recordings/%64ay-audio-upload", false},
		{"encoded exact literal declaration", []string{"PUT /{id}", "PUT /day-audio-upload"}, http.MethodPut, "/api/v1/recordings/%64ay-audio-upload", true},
		{"encoded request stays one segment", []string{"PUT /{id}", "PUT /day-audio-upload"}, http.MethodPut, "/api/v1/recordings/day%2Daudio%2Dupload", true},
		{"exact literal declaration", []string{"PUT /{id}", "PUT /day-audio-upload"}, http.MethodPut, dayAudio, true},
		{"legacy whole prefix", nil, http.MethodPut, dayAudio, true},
		{"ordinary id stays delegable", []string{"PUT /{id}"}, http.MethodPut, "/api/v1/recordings/rec-1", true},
		{"collection root declaration", []string{"GET /"}, http.MethodGet, "/api/v1/recordings", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RecordingRouteDelegable("recordings", tc.routes, tc.method, tc.path); got != tc.want {
				t.Fatalf("RecordingRouteDelegable(%v, %s %s) = %v, want %v", tc.routes, tc.method, tc.path, got, tc.want)
			}
		})
	}
}

func TestRecordingClassifiersKeepEscapedSlashesInOneSegment(t *testing.T) {
	if !MigratableRecordingRoute(http.MethodPut, "/api/v1/recordings/rec%2F1") {
		t.Fatal("PUT /api/v1/recordings/rec%2F1 must match PUT /{id}")
	}
	if !CoreReservedRecordingRoute(http.MethodGet, "/api/v1/recordings/rec%2F1/photos") {
		t.Fatal("GET /api/v1/recordings/rec%2F1/photos must stay a Core reserved read")
	}
	if MigratableRecordingRoute(http.MethodPut, "/api/v1/recordings/%2e%2e") {
		t.Fatal("an escaped dot segment must not match a recording route")
	}
}

func recordingRouteExample(route string) (method, path string) {
	method, path, _ = strings.Cut(route, " ")
	path = strings.ReplaceAll(path, "{id}", "r1")
	path = strings.ReplaceAll(path, "{n}", "2")
	return method, path
}
