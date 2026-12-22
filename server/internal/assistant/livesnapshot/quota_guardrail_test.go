package livesnapshot

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/prompts"
)

type guardrailDocumentSource struct {
	docs []devices.UsageQuotaDocument
}

func (s guardrailDocumentSource) UsageQuotaDocuments() []devices.UsageQuotaDocument { return s.docs }

func guardrailSource(observed string, readAt time.Time) guardrailDocumentSource {
	raw := `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example","pool_kind":"metered"}],"guardrails":[{"id":"example-weekly","provider":"example","mode":"soft_tiered","level":"pause_background","paused_workloads":["background_routine"],"warning":true,"observed_percent":` + observed + `}]}`
	return guardrailDocumentSource{docs: []devices.UsageQuotaDocument{
		devices.NewUsageQuotaDocument("example-source", "example-launcher", json.RawMessage(raw), readAt, false),
	}}
}

func TestQuotaGuardrailsAreCoarseAndStable(t *testing.T) {
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	first := Quota(nil, true, now, time.UTC, guardrailSource("70.1", now))
	second := Quota(nil, false, now, time.UTC, guardrailSource("70.9", now))
	if second == nil || len(second.Guardrails) != 1 {
		t.Fatalf("expected a fresh warning without accounts, got %+v", second)
	}
	if len(first.Guardrails) != 1 {
		t.Fatalf("guardrails = %+v, want one", first.Guardrails)
	}
	g := first.Guardrails[0]
	if g.Provider != "example" || g.Level != "pause_background" || !g.Warning {
		t.Fatalf("guardrail = %+v", g)
	}
	firstText := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: first})
	secondText := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: second})
	if firstText != secondText {
		t.Fatal("fine percentage movement changed the rendered snapshot")
	}
	if !strings.Contains(firstText, "example guardrail pause_background") {
		t.Fatalf("rendered snapshot lacks the coarse guardrail: %q", firstText)
	}
	if strings.Contains(firstText, "70.1") || strings.Contains(firstText, "70.9") {
		t.Fatalf("rendered snapshot leaked a fine percentage: %q", firstText)
	}
}

func TestQuotaGuardrailsOmitStaleUnknownAndNormal(t *testing.T) {
	now := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		raw  string
		at   time.Time
	}{
		{name: "stale", at: now.Add(-24 * time.Hour), raw: `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example"}],"guardrails":[{"provider":"example","mode":"soft_tiered","level":"pause_background","paused_workloads":["background_routine"]}]}`},
		{name: "unknown", at: now, raw: `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example"}],"guardrails":[{"provider":"example","mode":"soft_tiered","level":"future_level"}]}`},
		{name: "normal without warning", at: now, raw: `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example"}],"guardrails":[{"provider":"example","mode":"soft_tiered","level":"normal"}]}`},
		{name: "old extension", at: now, raw: `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := guardrailDocumentSource{docs: []devices.UsageQuotaDocument{
				devices.NewUsageQuotaDocument("example-source", "", json.RawMessage(tc.raw), tc.at, false),
			}}
			if got := Quota(nil, false, now, time.UTC, src); got != nil {
				t.Fatalf("unexpected line without accounts or fresh warnings: %+v", got)
			}
			if got := Quota(nil, true, now, time.UTC, src); len(got.Guardrails) != 0 {
				t.Fatalf("guardrails = %+v, want none", got.Guardrails)
			}
		})
	}
}
