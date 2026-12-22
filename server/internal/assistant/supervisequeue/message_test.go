package supervisequeue

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestRecheckExpiredReceiptPreservesDelivery(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		age             time.Duration
		queued, expired bool
	}{
		{"waiting", time.Minute, true, false},
		{"expired", 11 * time.Minute, true, true},
		{"not queued", 11 * time.Minute, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := db.RelayMessage[string, string]{OnceID: "once", TriedAt: now.Add(-tc.age), DeliveryQueued: tc.queued, LookAfter: now.Add(time.Minute), LaterID: 42}
			want := m
			if tc.expired {
				want.LookAfter = time.Time{}
			}
			RecheckExpiredReceipt(&m, now, 10*time.Minute)
			if m != want {
				t.Fatalf("receipt after recheck = %+v, want %+v", m, want)
			}
			encoded, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var decoded db.RelayMessage[string, string]
			if err = json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			want.LaterID = 0
			if decoded != want {
				t.Fatalf("persisted relay = %+v, want %+v", decoded, want)
			}
		})
	}
}
