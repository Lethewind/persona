package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestSegmentCarry(t *testing.T) {
	for _, mode := range []SegmentCarry{SegmentCarryReference, SegmentCarrySummary, SegmentCarryNone} {
		b, err := json.Marshal(NewSegmentRequest{Carry: mode})
		if err != nil {
			t.Fatal(err)
		}
		var decoded NewSegmentRequest
		if err := json.Unmarshal(b, &decoded); err != nil || !decoded.Carry.Valid() || decoded.Carry != mode {
			t.Fatalf("round trip %s: %+v, %v", b, decoded, err)
		}
	}
	for _, raw := range []string{`"other"`, `""`, `null`, `42`} {
		mode := SegmentCarrySummary
		if err := json.Unmarshal([]byte(raw), &mode); err == nil || mode != SegmentCarryUnknown || mode.Valid() {
			t.Fatalf("%s became %q, %v", raw, mode, err)
		}
	}
	for _, mode := range []SegmentCarry{SegmentCarryUnset, SegmentCarryUnknown, "future"} {
		if _, err := json.Marshal(NewSegmentRequest{Carry: mode}); err == nil {
			t.Fatalf("invalid mode %q was serialized", mode)
		}
	}
}
