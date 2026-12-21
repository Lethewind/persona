package machineresources

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeHost records the read options and returns fixed wire values.
type fakeHost struct {
	err              error
	empty            bool
	asked            []bool
	dispatch         []bool
	recommendExclude []bool
	requests         []assistantwire.PlacementRecommendRequest
}

func machineResourcesFixture() assistantwire.MachineResourcesResponse {
	return assistantwire.MachineResourcesResponse{
		Machines:        []assistantwire.MachineResourceSummary{{ID: wireids.MachineID("m1"), Name: "Studio", State: assistantwire.MachineResourceStateOnline, Online: true}},
		Recommendations: []assistantwire.MachinePlacementRecommendation{{MachineID: wireids.MachineID("m1"), Name: "Studio", Eligible: true, Rank: 1}},
		Complete:        true,
		ExcludedCount:   2,
	}
}

func (h *fakeHost) MachineResources(_ context.Context, query assistantwire.MachineResourcesQuery) (assistantwire.MachineResourcesResult, error) {
	if query.Capabilities {
		h.asked = append(h.asked, query.ExcludeSpaces)
		if h.err != nil {
			return assistantwire.MachineResourcesResult{}, h.err
		}
		if h.empty {
			return assistantwire.MachineResourcesResult{Capabilities: assistantwire.MachineCapabilitiesResponse{Mode: assistantwire.ManifestPlacementObserve}}, nil
		}
		return assistantwire.MachineResourcesResult{Capabilities: assistantwire.MachineCapabilitiesResponse{
			Mode: assistantwire.ManifestPlacementObserve,
			Machines: []assistantwire.MachineCapabilityEntry{
				{MachineID: wireids.MachineID("m1"), Name: "Studio", Online: true, Supported: true},
			},
			Drift: assistantwire.FleetCapabilityDriftSummary{Mode: assistantwire.ManifestPlacementObserve, NodesOnline: 1, NodesReported: 1},
		}}, nil
	}
	if query.Recommendation != nil {
		h.requests = append(h.requests, *query.Recommendation)
		h.recommendExclude = append(h.recommendExclude, query.ExcludeSpaces)
		if h.err != nil {
			return assistantwire.MachineResourcesResult{}, h.err
		}
		if h.empty {
			return assistantwire.MachineResourcesResult{}, nil
		}
		response := assistantwire.PlacementRecommendResponse{AutoMachineID: "m1", AutoMachineName: "Studio", Recommendations: machineResourcesFixture().Recommendations}
		return assistantwire.MachineResourcesResult{Recommendation: response}, nil
	}
	h.asked, h.dispatch = append(h.asked, query.ExcludeSpaces), append(h.dispatch, query.ForDispatch)
	if h.err != nil {
		return assistantwire.MachineResourcesResult{}, h.err
	}
	if h.empty {
		return assistantwire.MachineResourcesResult{Resources: assistantwire.MachineResourcesResponse{Complete: true}, DispatchResources: assistantwire.DispatchMachineResourcesResponse{Complete: true}}, nil
	}
	response := machineResourcesFixture()
	if query.ForDispatch {
		dispatch := assistantwire.DispatchMachineResourcesResponse{Complete: response.Complete, ExcludedCount: response.ExcludedCount,
			Machines: response.Machines, Recommendations: response.Recommendations, AutoMachineID: "m1"}
		return assistantwire.MachineResourcesResult{DispatchResources: dispatch}, nil
	}
	return assistantwire.MachineResourcesResult{Resources: response}, nil
}

func serve(t *testing.T, h *fakeHost, method, target, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	RegisterRoutes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }, h)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func get(t *testing.T, h *fakeHost, role string) *httptest.ResponseRecorder {
	t.Helper()
	return serve(t, h, http.MethodGet, "/api/v1/assistant/machine-resources", role, "")
}

// Extension and scoped tokens read both routes without space sessions; full and absent roles retain them.
func TestRouteLeavesOutSpacesForExtensionAndScopedTokens(t *testing.T) {
	for _, tc := range []struct {
		role string
		want bool
	}{{"extension", true}, {"scoped", true}, {"full", false}, {"", false}} {
		h := &fakeHost{}
		if rec := get(t, h, tc.role); rec.Code != http.StatusOK {
			t.Fatalf("role %q: status %d body %s", tc.role, rec.Code, rec.Body)
		}
		if rec := serve(t, h, http.MethodPost, "/api/v1/assistant/placement/recommend", tc.role, `{}`); rec.Code != http.StatusOK {
			t.Fatalf("role %q: recommend status %d body %s", tc.role, rec.Code, rec.Body)
		}
		if !slices.Equal(h.asked, []bool{tc.want}) || !slices.Equal(h.recommendExclude, []bool{tc.want}) {
			t.Fatalf("role %q: excludeSpaces get=%v recommend=%v, want %v", tc.role, h.asked, h.recommendExclude, tc.want)
		}
	}
}

func TestRouteAnswers503WhenTheReadFails(t *testing.T) {
	rec := get(t, &fakeHost{err: errors.New("machine list unavailable: hub away")}, "full")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "machine list unavailable: hub away") || strings.Contains(rec.Body.String(), `"machines"`) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

// The default answer is byte-identical to the original map encoding, including key order and the trailing newline.
func TestRouteAnswersMachinesRecommendationsCompleteAndExcludedCount(t *testing.T) {
	h := &fakeHost{}
	rec := get(t, h, "extension")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	fixture := machineResourcesFixture()
	legacy, err := json.Marshal(map[string]any{"machines": fixture.Machines, "recommendations": fixture.Recommendations, "complete": fixture.Complete, "excluded_count": fixture.ExcludedCount})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rec.Body.String(), string(legacy)+"\n"; got != want {
		t.Fatalf("default bytes changed:\ngot  %q\nwant %q", got, want)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for key := range got {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"complete", "excluded_count", "machines", "recommendations"}; !slices.Equal(keys, want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
}

func TestRouteDispatchIsExplicitAndAddsOnlyTheAutomaticChoice(t *testing.T) {
	h := &fakeHost{}
	rec := serve(t, h, http.MethodGet, "/api/v1/assistant/machine-resources?for_dispatch=1", "full", "")
	if rec.Code != http.StatusOK || !slices.Equal(h.dispatch, []bool{true}) {
		t.Fatalf("status %d dispatch %v body %s", rec.Code, h.dispatch, rec.Body)
	}
	var response assistantwire.DispatchMachineResourcesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.AutoMachineID != "m1" || response.HubFallback {
		t.Fatalf("dispatch fields = %+v", response)
	}
}

func TestRouteAnswersEmptyListsAsArrays(t *testing.T) {
	for _, target := range []string{"/api/v1/assistant/machine-resources", "/api/v1/assistant/machine-resources?for_dispatch=1"} {
		rec := serve(t, &fakeHost{empty: true}, http.MethodGet, target, "full", "")
		var got map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if string(got["machines"]) != "[]" || string(got["recommendations"]) != "[]" {
			t.Fatalf("target %s: machines %s recommendations %s", target, got["machines"], got["recommendations"])
		}
	}
	rec := serve(t, &fakeHost{empty: true}, http.MethodPost, "/api/v1/assistant/placement/recommend", "full", `{}`)
	if !strings.Contains(rec.Body.String(), `"recommendations":[]`) {
		t.Fatalf("recommend empty body %s", rec.Body)
	}
}

func TestPlacementRecommendRouteNormalizesTypedRequest(t *testing.T) {
	h := &fakeHost{}
	body := `{"plan_id":" plan-1 ","task_index":2,"os":" LINUX ","capabilities":["GPU"],"candidate_machines":[" Box ","Box"],"require_hub":true,"launcher":" codex ","tier":" fast ","host":" herdr ","pool":" pool ","cwd":" ~/repo ","workspace_mode":" none ","check_cwd":true}`
	rec := serve(t, h, http.MethodPost, "/api/v1/assistant/placement/recommend", "scoped", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if len(h.requests) != 1 {
		t.Fatalf("requests = %+v", h.requests)
	}
	got := h.requests[0]
	if got.PlanID != "plan-1" || got.TaskIndex != 2 || got.OS != "linux" || !slices.Equal(got.Capabilities, []string{"gpu"}) ||
		!slices.Equal(got.CandidateMachines, []string{"Box"}) || got.Launcher != "codex" || got.Tier != "fast" || got.Host != "herdr" ||
		got.Pool != "pool" || got.Cwd != "~/repo" || got.WorkspaceMode != assistantwire.WorkspaceModeNone || !got.RequireHub || !got.CheckCwd {
		t.Fatalf("normalized request = %+v", got)
	}
	var response assistantwire.PlacementRecommendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.AutoMachineID != "m1" || response.AutoMachineName != "Studio" {
		t.Fatalf("response = %+v err=%v", response, err)
	}
}

func TestPlacementRecommendRouteRejectsInvalidInputWithoutCallingHost(t *testing.T) {
	for _, body := range []string{`{"unknown":true}`, `{"workspace_mode":"invalid"}`, `{"task_index":-1}`, `{`} {
		h := &fakeHost{}
		rec := serve(t, h, http.MethodPost, "/api/v1/assistant/placement/recommend", "full", body)
		if rec.Code != http.StatusBadRequest || len(h.requests) != 0 {
			t.Fatalf("body %q: status %d requests %+v response %s", body, rec.Code, h.requests, rec.Body)
		}
	}
}

func TestMachineCapabilitiesRoute(t *testing.T) {
	h := &fakeHost{}
	rec := serve(t, h, http.MethodGet, "/api/v1/assistant/machine-capabilities", "extension", "")
	if rec.Code != http.StatusOK || !slices.Equal(h.asked, []bool{true}) {
		t.Fatalf("status=%d asked=%v body=%s", rec.Code, h.asked, rec.Body)
	}
	var resp assistantwire.MachineCapabilitiesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Mode != assistantwire.ManifestPlacementObserve || len(resp.Machines) != 1 || resp.Machines[0].MachineID != "m1" {
		t.Fatalf("unexpected capabilities response: %+v", resp)
	}

	emptyRec := serve(t, &fakeHost{empty: true}, http.MethodGet, "/api/v1/assistant/machine-capabilities", "full", "")
	if emptyRec.Code != http.StatusOK || !strings.Contains(emptyRec.Body.String(), `"machines":[]`) {
		t.Fatalf("empty capabilities body=%s", emptyRec.Body)
	}
}
