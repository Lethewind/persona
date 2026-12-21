package hubhealth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestHubBreakerAggregationAndMerge(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	var reg Registry
	cOK := reg.Get("m-ok", func() *Circuit {
		return NewCircuit("m-ok", DefaultConfig(), func() bool { return false }, nil, nil, nil)
	})
	cOK.Evaluate(NewSample(t0, true, false, ""))

	cWarn := reg.Get("m-warn", func() *Circuit {
		return NewCircuit("m-warn", DefaultConfig(), func() bool { return false }, nil, nil, nil)
	})
	cWarn.Evaluate(NewSample(t0, true, true, "manager_fg_pool_saturated"))
	cWarn.Evaluate(NewSample(t0.Add(12*time.Second), true, true, "manager_fg_pool_saturated"))

	cOverride := NewCircuit(assistantwire.AssistantID, DefaultConfig(), func() bool { return false }, nil, nil, nil)
	cOverride.Evaluate(NewSample(t0, true, true, "manager_db_unreachable"))
	cOverride.Evaluate(NewSample(t0.Add(25*time.Second), true, true, "manager_db_unreachable"))

	mgrSnaps := map[string][]assistantwire.BreakerSnapshot{
		"assistant": {
			{Name: "ai.upstream_gate", Scope: "api.example.com:gpt", State: assistantwire.BreakerPaused, Since: t0, Reason: "quota"},
			{Name: "models.purpose_circuit", Scope: "all", State: assistantwire.BreakerClosed},
		},
		"m-legacy": nil, // N-1 manager omits breakers
	}
	merged := CollectDeepBreakers(&reg, cOverride, true, t0.Add(5*time.Second).UnixNano(), mgrSnaps, t0)
	if len(merged) < 5 {
		t.Fatalf("merged=%+v", merged)
	}
	// Highest severity ("open") must sort before paused/degraded/closed.
	if merged[0].State != assistantwire.BreakerOpen || merged[1].State != assistantwire.BreakerOpen {
		t.Fatalf("expected open breakers first: %+v", merged[:3])
	}
	sawPrefixed := false
	for _, b := range merged {
		if b.Name == "ai.upstream_gate" && b.Scope == "manager:assistant/api.example.com:gpt" && b.State == assistantwire.BreakerPaused {
			sawPrefixed = true
		}
	}
	if !sawPrefixed {
		t.Fatalf("missing manager-prefixed breaker in %+v", merged)
	}

	// PG unreachable must surface hub.manager_health=open immediately even before the next 5s monitor tick.
	var emptyReg Registry
	pgDown := CollectDeepBreakers(&emptyReg, nil, false, 0, nil, t0)
	if len(pgDown) == 0 || pgDown[0].Name != "hub.manager_health" || pgDown[0].State != assistantwire.BreakerOpen || pgDown[0].Reason != "postgres_unreachable" {
		t.Fatalf("expected immediate postgres_unreachable open breaker, got %+v", pgDown)
	}
}

func TestReportDoctorBreakersStatusesAndLocales(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      any
		wantLevel string
		wantNotes int
	}{
		{
			name:   "200 all closed",
			status: http.StatusOK,
			body: map[string]any{"breakers": []assistantwire.BreakerSnapshot{
				{Name: "hub.manager_health", Scope: "all", State: assistantwire.BreakerClosed},
			}},
			wantLevel: "ok",
		},
		{
			name:   "503 open breaker reports problem",
			status: http.StatusServiceUnavailable,
			body: map[string]any{"breakers": []assistantwire.BreakerSnapshot{
				{Name: "hub.manager_health", Scope: "assistant", State: assistantwire.BreakerOpen, Reason: "manager_fg_pool_saturated"},
				{Name: "ai.upstream_gate", Scope: "manager:assistant/api.test", State: assistantwire.BreakerDegraded, Reason: "concurrency_cap=2"},
			}},
			wantLevel: "problem",
			wantNotes: 2,
		},
		{
			name:   "200 degraded only reports info",
			status: http.StatusOK,
			body: map[string]any{"breakers": []assistantwire.BreakerSnapshot{
				{Name: "models.channel_pace", Scope: "manager:assistant/ch", State: assistantwire.BreakerHalfOpen, Reason: "429_probe"},
			}},
			wantLevel: "info",
			wantNotes: 1,
		},
		{
			name:      "404 legacy hub degrades to info",
			status:    http.StatusNotFound,
			body:      map[string]any{"error": "not found"},
			wantLevel: "info",
		},
		{
			name:      "200 missing breakers field degrades to info",
			status:    http.StatusOK,
			body:      map[string]any{"ready": true},
			wantLevel: "info",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/health/deep" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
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
				var gotLevel, gotItem, gotDetail string
				var notes []string
				ReportDoctorBreakers(t.Context(), get, lang,
					func(it, d string) { gotLevel, gotItem, gotDetail = "ok", it, d },
					func(it, d string) { gotLevel, gotItem, gotDetail = "problem", it, d },
					func(it, d string) { gotLevel, gotItem, gotDetail = "info", it, d },
					func(n string) { notes = append(notes, n) },
				)
				if gotLevel != tc.wantLevel || len(notes) != tc.wantNotes {
					t.Fatalf("lang=%s level=%q notes=%d, want %q/%d (detail=%q)", lang, gotLevel, len(notes), tc.wantLevel, tc.wantNotes, gotDetail)
				}
				if strings.Contains(gotItem, "hub-doctor.") || strings.Contains(gotDetail, "hub-doctor.") {
					t.Fatalf("lang=%s leaked i18n key: %q / %q", lang, gotItem, gotDetail)
				}
				if gotLevel == "problem" && (strings.Contains(gotDetail, "see below") || strings.Contains(gotDetail, "见下面") || strings.Contains(gotDetail, "下記参照")) {
					t.Fatalf("lang=%s problem wording has dangling see-below for Next steps: %q", lang, gotDetail)
				}
			}
		})
	}
}
