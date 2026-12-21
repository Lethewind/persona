package wire

import (
	"encoding/json"
	"testing"
)

func TestKBMinutesDecisionAttribution(t *testing.T) {
	for _, raw := range []string{
		`{"decisions":[{"text":"Ship","at":1}],"markdown":"Ship"}`,
		`{"decisions":[{"text":"Ship","at":1,"who":"Ada"}],"markdown":"Ship"}`,
	} {
		if err := ValidateJSON("KBRecordingMinutes", []byte(raw)); err != nil {
			t.Fatal(err)
		}
		var m KBRecordingMinutes
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(m); err != nil || string(got) != raw {
			t.Fatalf("round trip: %s, %v", got, err)
		}
	}
	for _, raw := range []string{
		`{"decisions":[{"text":"Ship","at":1,"who":42}],"markdown":"Ship"}`,
		`{"decisions":[{"text":"Ship","at":1,"whom":"Ada"}],"markdown":"Ship"}`,
		`{"open":[{"text":"When?","at":1,"who":"Ada"}],"markdown":"Ship"}`,
		`{"decisions":[{"who":"Ada"}],"markdown":"Ship"}`,
	} {
		if err := ValidateJSON("KBRecordingMinutes", []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
