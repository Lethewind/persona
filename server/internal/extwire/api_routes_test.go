package extwire

import (
	"net/http"
	"testing"
)

func TestAPIPrefixMatchesRoute(t *testing.T) {
	legacy := APIPrefix{Prefix: "recordings"}
	for _, request := range []struct {
		method, path string
	}{
		{"GET", "/api/v1/recordings"},
		{"POST", "/api/v1/recordings/r1/photos"},
		{"DELETE", "/api/v1/recordings/r1/photos/2"},
	} {
		if !legacy.MatchesRoute(request.method, request.path) {
			t.Errorf("empty Routes must keep whole-prefix matching for %s %s", request.method, request.path)
		}
	}
	if legacy.MatchesRoute("GET", "/api/v1/recordings-other/x") {
		t.Fatal("a similar prefix segment must not match")
	}
	if legacy.MatchesRoute("GET", "/api/v1/other/recordings/x") {
		t.Fatal("another prefix must not match")
	}

	api := APIPrefix{Prefix: "recordings", Routes: []string{
		"PUT /{id}",
		"POST /{id}/photos",
		"GET /{id}/audio",
		"HEAD /{id}/audio",
		"GET /{id}/artifacts/{n}",
		"GET /",
	}}
	cases := []struct {
		method, path string
		want         bool
	}{
		{"PUT", "/api/v1/recordings/r1", true},
		{"GET", "/api/v1/recordings/r1", false},
		{"HEAD", "/api/v1/recordings/r1", false},
		{"PUT", "/api/v1/recordings/r1/title", false},
		{"POST", "/api/v1/recordings/r1/photos", true},
		{"GET", "/api/v1/recordings/r1/photos", false},
		{"GET", "/api/v1/recordings/r1/audio", true},
		{"HEAD", "/api/v1/recordings/r1/audio", true},
		{"GET", "/api/v1/recordings/r1/artifacts/03", true},
		{"GET", "/api/v1/recordings/r1/artifacts", false},
		{"GET", "/api/v1/recordings", true},
		{"GET", "/api/v1/recordings/", true},
		{"GET", "/api/v1/recordings/r1", false},
		{"POST", "/api/v1/recordings/r1/audio", false},
	}
	for _, tc := range cases {
		if got := api.MatchesRoute(tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestMatchRoutePatternsMethodAndTemplates(t *testing.T) {
	patterns := []string{
		"GET /api/v1/recordings/{id}/photos",
		"HEAD /api/v1/recordings/{id}/photos/{n}",
		"DELETE /api/v1/kb/recordings/{id}",
	}
	cases := []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/v1/recordings/r1/photos", true},
		{"HEAD", "/api/v1/recordings/r1/photos", false},
		{"HEAD", "/api/v1/recordings/r1/photos/2", true},
		{"GET", "/api/v1/recordings/r1/photos/2", false},
		{"DELETE", "/api/v1/kb/recordings/r1", true},
		{"POST", "/api/v1/kb/recordings/r1", false},
		{"DELETE", "/api/v1/kb/recordings/r1/extra", false},
	}
	for _, tc := range cases {
		if got := MatchRoutePatterns(patterns, tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestRouteMatchingKeepsEscapedSlashesInOneSegment(t *testing.T) {
	files := APIPrefix{Prefix: "files", Routes: []string{"GET /{name}"}}
	if !files.MatchesRoute(http.MethodGet, "/api/v1/files/a%2Fb") {
		t.Fatal("GET /api/v1/files/a%2Fb must match GET /{name} as one escaped segment")
	}
	if files.MatchesRoute(http.MethodGet, "/api/v1/files/a/b") {
		t.Fatal("the decoded two-segment path must not match GET /{name}")
	}
	recordings := APIPrefix{Prefix: "recordings", Routes: []string{"PUT /{id}"}}
	if !recordings.MatchesRoute(http.MethodPut, "/api/v1/recordings/rec%2F1") {
		t.Fatal("PUT /api/v1/recordings/rec%2F1 must match PUT /{id}")
	}
	if !MatchRoutePatterns([]string{"GET /api/v1/recordings/{id}/photos"}, http.MethodGet, "/api/v1/recordings/a%2Fb/photos") {
		t.Fatal("an escaped recording id must stay one segment in the Core classifier")
	}
}

func TestRouteMatchingDecodesLiteralSegments(t *testing.T) {
	api := APIPrefix{Prefix: "files", Routes: []string{"GET /café", "PUT /day-audio-upload"}}
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/api/v1/files/caf%C3%A9", true},
		{http.MethodGet, "/api/v1/files/café", true},
		{http.MethodGet, "/api/v1/files/caf%c3%a9", true},
		{http.MethodGet, "/api/v1/files/caf%C3%A9/extra", false},
		{http.MethodPut, "/api/v1/files/%64ay-audio-upload", true},
		{http.MethodPut, "/api/v1/files/day%2Daudio%2Dupload", true},
	} {
		if got := api.MatchesRoute(tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}

	// Decoding is per raw segment: %2F never turns one segment into a literal two-segment route.
	patterns := []string{"GET /api/v1/files/a/b"}
	if MatchRoutePatterns(patterns, http.MethodGet, "/api/v1/files/a%2Fb") {
		t.Fatal("an encoded slash must not match a two-segment literal pattern")
	}
}

func TestRouteMatchingRejectsUnsafeOrEmptySegments(t *testing.T) {
	pattern := []string{"PUT /api/v1/recordings/{id}"}
	for _, path := range []string{
		"/api/v1/recordings/..",
		"/api/v1/recordings/%2e%2e",
		"/api/v1/recordings/%2E%2E",
		"/api/v1/recordings/%2e%2e%2fetc",
		"/api/v1/recordings//rec-1",
		"/api/v1/recordings/rec-1/../other",
	} {
		if MatchRoutePatterns(pattern, http.MethodPut, path) {
			t.Errorf("unsafe path %q matched %v", path, pattern)
		}
	}
}
