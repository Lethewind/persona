package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestRootWiringAssembly walks the real root assembly chain over httptest: the Service mux registers
// GET /api/v1/assistant/overview-digest (via Service.New -> overviewDigestRoutes), the overviewdigest handler
// calls the root *Service.OverviewDigestInput Source, which assembles the hydrated read/category/direction/
// schedule inputs, and Build writes the digest. It lives in the subpackage's external test so the assistant-root
// line/file ratchets are untouched (no root test file or lines added). A storeless in-memory service is enough
// for the empty-data path; the lifecycle reader assertion simply degrades to no signals.
func TestRootWiringAssembly(t *testing.T) {
	hub := assistant.NewBusHub(assistant.BusOptions{
		Hub:   "http://127.0.0.1:1",
		Token: "jb_test",
		Logf:  func(string, ...any) {},
	})
	svc := assistant.New(assistant.Options{Hub: hub, Logf: func(string, ...any) {}})

	if !containsRoute(svc.Routes(), assistantwire.RouteOverviewDigest) {
		t.Fatalf("root Service routes = %v; missing %s", svc.Routes(), assistantwire.RouteOverviewDigest)
	}
	if overviewdigest.RoutePattern != assistantwire.RouteOverviewDigest {
		t.Fatalf("RoutePattern alias = %q", overviewdigest.RoutePattern)
	}

	req := httptest.NewRequest("GET", "/api/v1/assistant/overview-digest?axis=category&limit=10", nil)
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("assembly status = %d body = %s", rec.Code, rec.Body.String())
	}
	var d assistantwire.OverviewDigest
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode digest: %v body=%s", err, rec.Body.String())
	}
	if d.Axis != "category" {
		t.Fatalf("axis = %q, want category", d.Axis)
	}
	if d.GeneratedAt.IsZero() {
		t.Fatal("GeneratedAt must be populated by Build")
	}
	// Empty slices are omitempty on the wire, so a storeless service decodes them as nil; the web client
	// defaults missing arrays to empty. The assembly chain itself returned 200 with a valid digest.
	if len(d.TopN) != 0 || len(d.Clusters) != 0 {
		t.Fatalf("storeless assembly should be empty, got top=%d clusters=%d", len(d.TopN), len(d.Clusters))
	}
}

func TestAcceptanceThroughServiceAssembly(t *testing.T) {
	ctx := context.Background()
	store := &platformtest.MemStore{}
	hub := assistant.NewBusHub(assistant.BusOptions{Hub: "http://127.0.0.1:1", Token: "jb_test", Logf: func(string, ...any) {}})
	service := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	create := func(title string) string {
		t.Helper()
		res := httptest.NewRecorder()
		service.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":`+strconvQuote(title)+`}`)))
		if res.Code != http.StatusOK {
			t.Fatalf("create %q = %d: %s", title, res.Code, res.Body)
		}
		var out struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Todo.ID
	}
	acceptanceID := create("Synthetic accepted work")
	if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{
		acceptanceID: map[string]any{"asked_at": now.Add(-26 * time.Hour), "no_card": true},
	}); err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	service.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/overview-digest?limit=10", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("digest = %d: %s", res.Code, res.Body)
	}
	var digest assistantwire.OverviewDigest
	if err := json.Unmarshal(res.Body.Bytes(), &digest); err != nil {
		t.Fatal(err)
	}
	acceptance := findItem(t, digest, acceptanceID)
	if acceptance.Kind != assistantwire.OverviewDigestKindAcceptance || acceptance.WaitKind != assistantwire.OverviewDigestWaitAcceptance ||
		!slices.Equal(codes(acceptance), []string{overviewdigest.CodeAcceptanceWaitingAge}) {
		t.Fatalf("assembled acceptance = %+v", acceptance)
	}
	if len(digest.TopN) != 1 || digest.Totals == nil || digest.Totals.AcceptancePending != 1 || digest.Totals.WaitingOnOwner != 0 {
		t.Fatalf("assembled totals = %+v", digest.Totals)
	}
	if acceptance.DeepLink == nil || acceptance.DeepLink.TodoID != assistantwire.OverviewDigestID(acceptanceID) {
		t.Fatalf("assembled acceptance deep link = %+v", acceptance.DeepLink)
	}
}

func containsRoute(routes []string, want string) bool {
	for _, r := range routes {
		if r == want {
			return true
		}
	}
	return false
}

func codes(pri assistantwire.OverviewPriorityItem) []string {
	out := make([]string, 0, len(pri.Reasons))
	for _, r := range pri.Reasons {
		out = append(out, r.Code)
	}
	return out
}

func findItem(t *testing.T, d assistantwire.OverviewDigest, id string) assistantwire.OverviewPriorityItem {
	t.Helper()
	for _, p := range d.TopN {
		if string(p.ID) == id {
			return p
		}
	}
	t.Fatalf("item %q not in TopN %v", id, topIDs(d))
	return assistantwire.OverviewPriorityItem{}
}

func topIDs(d assistantwire.OverviewDigest) []string {
	out := make([]string, 0, len(d.TopN))
	for _, p := range d.TopN {
		out = append(out, string(p.ID))
	}
	return out
}

func strconvQuote(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
