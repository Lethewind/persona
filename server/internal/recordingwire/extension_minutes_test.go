package recordingwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteDecisionAttribution(t *testing.T) {
	for _, raw := range []string{
		`{"decisions":[{"text":"Ship","at":1}],"markdown":"Ship"}`,
		`{"decisions":[{"text":"Ship","at":1,"photo":2,"artifact":3,"who":"Ada"}],"markdown":"Ship"}`,
	} {
		var in RecordingWriteMinutes
		d := json.NewDecoder(strings.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&in); err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(in); err != nil || string(got) != raw {
			t.Fatalf("write round trip: %s, %v", got, err)
		}
		var stored Minutes
		if err := json.Unmarshal([]byte(raw), &stored); err != nil || len(stored.Decisions) != 1 || stored.Decisions[0] != in.Decisions[0] {
			t.Fatalf("stored decisions: %+v, %v", stored.Decisions, err)
		}
	}
	for _, raw := range []string{
		`{"decisions":[{"text":"Ship","at":1,"whom":"Ada"}]}`,
		`{"decisions":[{"text":"Ship","at":1,"who":42}]}`,
		`{"open":[{"text":"When?","at":1,"who":"Ada"}]}`,
	} {
		d := json.NewDecoder(strings.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(new(RecordingWriteMinutes)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
