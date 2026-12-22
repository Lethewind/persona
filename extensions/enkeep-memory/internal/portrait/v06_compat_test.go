package portrait

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestV06PortraitLegacyJSONCompatibility(t *testing.T) {
	legacyJSON := `{
		"version": 1,
		"generated_at": "2026-11-20T00:00:00Z",
		"mode": "deterministic",
		"basis_hash": "abc123",
		"sections": [],
		"confirmed_count": 0,
		"guardrail_count": 0,
		"proposed_count": 0,
		"sensitive_count": 0
	}`

	var pt Portrait
	if err := json.Unmarshal([]byte(legacyJSON), &pt); err != nil {
		t.Fatalf("unmarshal legacy 0.5.4 portrait failed: %v", err)
	}
	if len(pt.RejectedLineages) != 0 {
		t.Fatalf("expected empty RejectedLineages on legacy portrait, got %+v", pt.RejectedLineages)
	}

	out, err := json.Marshal(&pt)
	if err != nil {
		t.Fatalf("marshal legacy portrait failed: %v", err)
	}
	if strings.Contains(string(out), `"rejected_lineages"`) {
		t.Fatalf("re-marshaled legacy portrait unexpectedly emitted rejected_lineages: %s", out)
	}

	pt.RejectedLineages = []entry.LineageTombstone{
		entry.NewLineageTombstone("lg-1111111111", []string{"i-2", "i-1"}, "2026-12-01", "portrait_rejected"),
	}
	out2, err := json.Marshal(&pt)
	if err != nil {
		t.Fatal(err)
	}
	var pt2 Portrait
	if err := json.Unmarshal(out2, &pt2); err != nil {
		t.Fatal(err)
	}
	if len(pt2.RejectedLineages) != 1 || pt2.RejectedLineages[0].LedgerRef != "lg-1111111111" ||
		!slices.Equal(pt2.RejectedLineages[0].EvidenceIDs, []string{"i-1", "i-2"}) {
		t.Fatalf("unexpected RejectedLineages round-trip: %+v", pt2.RejectedLineages)
	}
}
