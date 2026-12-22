package entry

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestV07EntryIngestedAtOmitemptyAndClone(t *testing.T) {
	legacyJSON := `{
		"id": "i-legacy-062",
		"facet": "interaction",
		"grain": "action",
		"text": "Confirm target environment before running migration scripts",
		"impact": {"moment": "use_object", "action": "confirm target environment"},
		"evidence": [{"source": "S1", "ref": "chats/demo-1", "day": "2026-11-10", "role": "user", "quote": "check env first"}],
		"first": "2026-11-10",
		"last": "2026-11-10",
		"count": 1,
		"status": "candidate",
		"origin": "behavior",
		"updated": "2026-11-10T00:00:00Z"
	}`

	var e Entry
	if err := json.Unmarshal([]byte(legacyJSON), &e); err != nil {
		t.Fatalf("unmarshal legacy 0.6.2 entry failed: %v", err)
	}
	if e.IngestedAt != "" {
		t.Fatalf("expected empty IngestedAt for legacy entry, got %q", e.IngestedAt)
	}
	out, err := json.Marshal(&e)
	if err != nil {
		t.Fatalf("marshal legacy entry failed: %v", err)
	}
	if strings.Contains(string(out), `"ingested_at"`) {
		t.Fatalf("re-marshaled legacy entry unexpectedly emitted ingested_at: %s", string(out))
	}

	e.IngestedAt = "2026-11-12T04:15:00Z"
	cp := e.Clone()
	if cp.IngestedAt != e.IngestedAt {
		t.Fatalf("Clone() did not preserve IngestedAt: got %q want %q", cp.IngestedAt, e.IngestedAt)
	}
	roundTrip, err := json.Marshal(cp)
	if err != nil {
		t.Fatalf("marshal entry with IngestedAt failed: %v", err)
	}
	var decoded Entry
	if err := json.Unmarshal(roundTrip, &decoded); err != nil {
		t.Fatalf("unmarshal entry with IngestedAt failed: %v", err)
	}
	if decoded.IngestedAt != "2026-11-12T04:15:00Z" {
		t.Fatalf("decoded IngestedAt = %q, want %q", decoded.IngestedAt, "2026-11-12T04:15:00Z")
	}
}
