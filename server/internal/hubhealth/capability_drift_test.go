package hubhealth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// T2c: `personad hub doctor` renders fleet capability drift as ok (no drift) or info + note (drifted),
// NEVER problem, across all supported locales.
func TestReportDoctorCapabilityDriftReportOnlyAllLocales(t *testing.T) {
	drifted := &assistantwire.FleetCapabilityDriftSummary{
		Mode:          assistantwire.ManifestPlacementObserve,
		NodesOnline:   3,
		NodesReported: 3,
		Drifted:       true,
		Items: []assistantwire.CapabilityDriftItem{
			{
				Kind:    assistantwire.CapabilityDriftCLI,
				Subject: "go",
				Variants: []assistantwire.CapabilityDriftVariant{
					{Value: "1.26.0", MachineIDs: []wireids.MachineID{"m2"}},
					{Value: "1.27.1", MachineIDs: []wireids.MachineID{"m1", "m3"}},
				},
				Summary: "1.26.0=[m2]; 1.27.1=[m1,m3]",
			},
			{
				Kind:    assistantwire.CapabilityDriftSkills,
				Subject: "shared_skills",
				Summary: "s1-aaa=[m1,m3]; s1-bbb=[m2]",
			},
		},
	}
	clean := &assistantwire.FleetCapabilityDriftSummary{
		Mode:          assistantwire.ManifestPlacementObserve,
		NodesOnline:   3,
		NodesReported: 3,
		Drifted:       false,
	}

	cases := []struct {
		name           string
		body           any
		wantDriftLevel string
		wantNotes      int
	}{
		{
			name: "3-node drift emits info and notes never problem",
			body: map[string]any{
				"ready": true,
				"breakers": []assistantwire.BreakerSnapshot{
					{Name: "hub.manager_health", Scope: "all", State: assistantwire.BreakerClosed},
				},
				"manager": map[string]any{
					"ok":               true,
					"capability_drift": drifted,
				},
			},
			wantDriftLevel: "info",
			wantNotes:      2,
		},
		{
			name: "multi-manager fallback emits info and notes never problem",
			body: map[string]any{
				"ready": true,
				"breakers": []assistantwire.BreakerSnapshot{
					{Name: "hub.manager_health", Scope: "all", State: assistantwire.BreakerClosed},
				},
				"managers": map[string]any{
					"mgr-1": map[string]any{
						"connected": true,
						"report": map[string]any{
							"ok":               true,
							"capability_drift": drifted,
						},
					},
				},
			},
			wantDriftLevel: "info",
			wantNotes:      2,
		},
		{
			name: "clean 3-node fleet emits ok and zero notes",
			body: map[string]any{
				"ready": true,
				"breakers": []assistantwire.BreakerSnapshot{
					{Name: "hub.manager_health", Scope: "all", State: assistantwire.BreakerClosed},
				},
				"manager": map[string]any{
					"ok":               true,
					"capability_drift": clean,
				},
			},
			wantDriftLevel: "ok",
			wantNotes:      0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(tc.body)
			}))
			defer srv.Close()
			get := func(ctx context.Context, path string) (*http.Response, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
				if err != nil {
					return nil, err
				}
				return srv.Client().Do(req)
			}
			for _, lang := range i18n.Langs {
				var okCalls, infoCalls, problemCalls []string
				var notes []string
				ReportDoctorBreakers(t.Context(), get, lang,
					func(item, detail string) { okCalls = append(okCalls, item+": "+detail) },
					func(item, detail string) { problemCalls = append(problemCalls, item+": "+detail) },
					func(item, detail string) { infoCalls = append(infoCalls, item+": "+detail) },
					func(n string) { notes = append(notes, n) },
				)
				if len(problemCalls) != 0 {
					t.Fatalf("lang=%s capability drift must never emit problem, got %v", lang, problemCalls)
				}
				if len(notes) != tc.wantNotes {
					t.Fatalf("lang=%s notes=%d (%v), want %d", lang, len(notes), notes, tc.wantNotes)
				}
				switch tc.wantDriftLevel {
				case "info":
					if len(infoCalls) != 1 || len(okCalls) != 1 {
						t.Fatalf("lang=%s ok=%v info=%v, want 1 ok (breakers) + 1 info (drift)", lang, okCalls, infoCalls)
					}
				case "ok":
					if len(okCalls) != 2 || len(infoCalls) != 0 {
						t.Fatalf("lang=%s ok=%v info=%v, want 2 ok + 0 info", lang, okCalls, infoCalls)
					}
				}
				for _, line := range append(append(okCalls, infoCalls...), notes...) {
					if strings.Contains(line, "hub-doctor.") {
						t.Fatalf("lang=%s leaked i18n key: %q", lang, line)
					}
				}
			}
		})
	}
}
