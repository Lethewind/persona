package supervisequeue

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/db"
)

// Copy the settings row after binding, before any in-memory waiter runs.
func TestConfirmedLeaseSuccessor(t *testing.T) {
	for _, tc := range []struct {
		name, receiver string
		input          int
		retain         bool
		want           int
		generation     uint64
	}{
		{"in-flight", "", 0, false, 1, 0},
		{"unreadable", "fork", supervisepure.UnknownInput, true, 1, 0},
		{"wrong-receiver", "other", supervisepure.RelayInput, false, 1, 0},
		{"background", "fork", supervisepure.RelayInput, true, 1, 1},
		{"terminal", "fork", supervisepure.RelayInput, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			r := Sending("base", now)
			if tc.receiver != "" {
				var obs Observations[struct{}]
				obs.Include(struct{}{}, r, "machine", "id", now)
				read := func(string) (string, int) {
					if tc.input == supervisepure.UnknownInput {
						return "", tc.input
					}
					return "id", tc.input
				}
				take := func(string, struct{}, uint64, bool) bool {
					t.Fatal("consumed before acknowledgment")
					return false
				}
				_, wait := ResolveEnd(obs, "machine", tc.receiver, "base", func(a, b string) bool { return a == b }, read, take, nil, nil, now, tc.retain)
				if wait == nil {
					t.Fatal("end was not registered")
				}
			}
			r.Bind("fork", true)
			doc := NewLeaseDocument(map[string]struct{}{})
			doc.Record(struct{}{}, r, "id", false, false)
			var retired Retirements
			retired.Remember("base", "id")
			doc.Track(&retired)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			var loaded LeaseDocument[struct{}]
			if err := json.Unmarshal(raw, &loaded); err != nil {
				t.Fatal(err)
			}
			count := 0
			loaded.Restore(func(struct{}) string { return "id" }, func(base string, _ struct{}, restored *Receipt, _, _ bool) {
				count++
				if base != "base" || !restored.Owns(tc.generation) {
					t.Errorf("wrong restored lease for %s, want generation %d", base, tc.generation)
				}
			})
			var recovered Retirements
			loaded.Committed(&recovered)
			if count != tc.want || !recovered.Delivered("base", "id") {
				t.Fatalf("restored %d, want %d with delivery remembered", count, tc.want)
			}
		})
	}
}

func TestRestoreAcceptanceKeepsAttempt(t *testing.T) {
	now := time.Now().UTC()
	attempt := now.Add(-time.Minute)
	installed := attempt.Add(time.Millisecond)
	r := Sending("base", attempt)
	r.accepted = true
	for _, tc := range []struct {
		name  string
		tried time.Time
		want  bool
	}{
		{"same", attempt, true},
		{"earlier", attempt.Add(-time.Second), false},
		{"replacement", attempt.Add(time.Second), false},
		{"missing", time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := db.RelayMessage[int, int]{TriedAt: tc.tried, DoubtedAt: attempt.Add(-time.Hour)}
			old := m
			changed := RestoreAcceptance(r, installed, &m, now, time.Hour)
			if changed != tc.want || m.DeliveryQueued != tc.want || m.TriedAt != old.TriedAt || m.DoubtedAt != old.DoubtedAt {
				t.Fatalf("changed=%v queued=%v tried=%v doubt=%v", changed, m.DeliveryQueued, m.TriedAt, m.DoubtedAt)
			}
		})
	}
	m := db.RelayMessage[int, int]{TriedAt: attempt}
	if RestoreAcceptance(r, installed, &m, now, time.Minute) || m.DeliveryQueued {
		t.Fatal("expired wait revived")
	}
}
