package entry

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestEraFieldLegacyStateByteStable pins the Evidence.Era / EraHistory addition
// to zero-migration compatibility: a legacy state.json Entry/Evidence
// fragment that has no "era" key loads with Era="" and re-serializes
// byte-for-byte identical (the new field is omitempty and sits after the
// existing fields). The frozen legacy constants live in envelope_json_test.go
// (same package test binary).
func TestEraFieldLegacyStateByteStable(t *testing.T) {
	for name, legacy := range map[string]string{
		"entry":    legacyEntryJSON,
		"evidence": legacyEvidenceJSON,
	} {
		t.Run(name, func(t *testing.T) {
			var ev Evidence
			var e Entry
			var got []byte
			if name == "entry" {
				if err := json.Unmarshal([]byte(legacy), &e); err != nil {
					t.Fatalf("unmarshal legacy entry: %v", err)
				}
				if len(e.Evidence) != 1 || e.Evidence[0].Era != "" {
					t.Fatalf("legacy entry evidence era must be empty: %+v", e.Evidence)
				}
				b, err := json.Marshal(&e)
				if err != nil {
					t.Fatalf("marshal entry: %v", err)
				}
				got = b
			} else {
				if err := json.Unmarshal([]byte(legacy), &ev); err != nil {
					t.Fatalf("unmarshal legacy evidence: %v", err)
				}
				if ev.Era != "" {
					t.Fatalf("legacy evidence era must be empty: %q", ev.Era)
				}
				b, err := json.Marshal(&ev)
				if err != nil {
					t.Fatalf("marshal evidence: %v", err)
				}
				got = b
			}
			if string(got) != legacy {
				t.Fatalf("legacy %s round-trip changed bytes\nwant: %s\ngot:  %s", name, legacy, string(got))
			}
			if strings.Contains(string(got), `"era"`) {
				t.Fatalf("re-serialized legacy %s must not contain the new era key: %s", name, string(got))
			}
		})
	}
}

// TestEraHistoryShape pins the new contract name/value and round-trip for
// stamped history evidence.
func TestEraHistoryShape(t *testing.T) {
	ev := Evidence{
		Source: SrcChat, Ref: "chats/synth-history", Day: "2015-06-01", N: 4,
		Who: WhoSelf, Role: "user", Era: EraHistory,
	}
	b, err := json.Marshal(&ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)
	if !strings.Contains(s, `"era":"history"`) {
		t.Fatalf("stamped evidence missing era key: %s", s)
	}
	var back Evidence
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.Era != EraHistory {
		t.Fatalf("era round trip = %q", back.Era)
	}
	if EraHistory != "history" {
		t.Fatalf("EraHistory contract value must be exactly \"history\", got %q", EraHistory)
	}
}
