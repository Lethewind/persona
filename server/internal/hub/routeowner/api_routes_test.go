package routeowner

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestAPIOwnerCarriesTheMatchingDeclaration(t *testing.T) {
	const (
		prefix = "files"
		other  = "m-0b0b0b"
	)
	reports := map[string][]extwire.APIPrefix{
		assistantwire.AssistantID: {{Prefix: prefix, Routes: []string{"GET /a"}}},
		other: {{
			Prefix: prefix,
			Routes: []string{"POST /b"},
			Receipts: []extwire.APIReceipt{{
				Method: http.MethodPost, Path: "/b", Kind: "file_write",
			}},
		}},
	}
	reporters := []string{assistantwire.AssistantID, other}
	lookup := func(id string) []extwire.APIPrefix { return reports[id] }

	owner, api := APIOwner("", assistantwire.AssistantID, reporters, lookup, prefix, http.MethodPost, "/api/v1/files/b")
	if owner != other || api == nil || len(api.Receipts) != 1 || api.Receipts[0].Kind != "file_write" {
		t.Fatalf("POST /b selected owner=%q api=%+v, want %s and its receipt", owner, api, other)
	}
	owner, api = APIOwner("", other, reporters, lookup, prefix, http.MethodGet, "/api/v1/files/a")
	if owner != assistantwire.AssistantID || api == nil {
		t.Fatalf("GET /a selected owner=%q api=%+v, want the built-in manager", owner, api)
	}

	// A named manager that did not declare the route must not fall through to the default or another manager.
	owner, api = APIOwner(assistantwire.AssistantID, other, reporters, lookup, prefix, http.MethodPost, "/api/v1/files/b")
	if owner != "" || api != nil {
		t.Fatalf("named non-declaring manager selected owner=%q api=%+v, want isolation", owner, api)
	}
	owner, api = APIOwner(other, assistantwire.AssistantID, reporters, lookup, prefix, http.MethodPost, "/api/v1/files/b")
	if owner != other || api == nil {
		t.Fatalf("named declaring manager selected owner=%q api=%+v", owner, api)
	}

	if got := PrefixOwner("", assistantwire.AssistantID, reporters, lookup, prefix); got != assistantwire.AssistantID {
		t.Fatalf("prefix owner = %q, want the default assistant", got)
	}
	if got := PrefixOwner("", other, reporters, lookup, prefix); got != other {
		t.Fatalf("prefix owner = %q, want the default other manager", got)
	}
}

func TestAPIOwnerDoesNotLetWildcardTakeLiteralRecordingRoute(t *testing.T) {
	const manager = "m-recordings"
	reports := map[string][]extwire.APIPrefix{
		manager: {{Prefix: "recordings", Routes: []string{"PUT /{id}"}}},
	}
	lookup := func(id string) []extwire.APIPrefix { return reports[id] }
	reporters := []string{manager}
	literal := "/api/v1/recordings/day-audio-upload"

	if owner, api := APIOwner("", manager, reporters, lookup, "recordings", http.MethodPut, literal); owner != "" || api != nil {
		t.Fatalf("wildcard selected literal route: owner=%q api=%+v", owner, api)
	}
	if owner, api := APIOwner("", manager, reporters, lookup, "recordings", http.MethodPut, "/api/v1/recordings/%64ay-audio-upload"); owner != "" || api != nil {
		t.Fatalf("encoded literal bypassed Core route priority: owner=%q api=%+v", owner, api)
	}
	if owner, api := APIOwner("", manager, reporters, lookup, "recordings", http.MethodPut, "/api/v1/recordings/rec-1"); owner != manager || api == nil {
		t.Fatalf("ordinary recording selected owner=%q api=%+v", owner, api)
	}

	reports[manager] = append(reports[manager], extwire.APIPrefix{
		Prefix: "recordings", Routes: []string{"PUT /day-audio-upload"},
	})
	if owner, api := APIOwner("", manager, reporters, lookup, "recordings", http.MethodPut, literal); owner != manager || api == nil {
		t.Fatalf("exact literal declaration selected owner=%q api=%+v", owner, api)
	}
}
