package extwire

import "testing"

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
