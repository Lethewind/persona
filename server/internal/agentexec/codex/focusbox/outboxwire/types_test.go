package outboxwire

import (
	"encoding/json"
	"testing"
)

func TestStateCompatibility(t *testing.T) {
	for _, raw := range []string{"held", "unknown", "queued", "consumed", "cancelled", "", "future"} {
		t.Run(raw, func(t *testing.T) {
			// The RPC uses a lowercase key. Local messages keep Go's original field names.
			device := `{"id":"m","state":"` + raw + `"}`
			legacy := struct {
				ID          MessageID
				Text, State string
				Digest      [32]byte
			}{ID: "m", Text: "test", State: raw, Digest: [32]byte{42}}
			local, err := json.Marshal(legacy)
			if err != nil {
				t.Fatal(err)
			}
			var entry Entry
			var msg Message
			for _, tc := range []struct {
				wire string
				dst  any
			}{{device, &entry}, {string(local), &msg}} {
				if err := json.Unmarshal([]byte(tc.wire), tc.dst); err != nil {
					t.Fatal(err)
				}
				got, err := json.Marshal(tc.dst)
				if err != nil || string(got) != tc.wire {
					t.Fatalf("round trip = %s, err = %v, want %s", got, err, tc.wire)
				}
			}
			wantValid := raw != "" && raw != "future"
			if msg.State != State(raw) || entry.State != msg.State || msg.State.Valid() != wantValid {
				t.Fatalf("message = %q, entry = %q, want %q (valid %t)", msg.State, entry.State, raw, wantValid)
			}
		})
	}
}
