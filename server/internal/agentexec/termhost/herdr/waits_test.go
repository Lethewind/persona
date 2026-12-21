package herdr

import "testing"

// TestWaitsTellsACardsChange is the card-status dedup moved with the waits
// core from internal/node/herdrevents.go.
func TestWaitsTellsACardsChange(t *testing.T) {
	var w waits
	for i, c := range []struct {
		pane    string
		blocked bool
		want    bool
	}{
		{"w1:p1", false, true}, // first heard of
		{"w1:p1", false, false},
		{"w1:p1", true, true},
		{"w1:p1", true, false},
		{"w1:p1", false, true},
		{"w1:p2", true, true},
	} {
		if got := w.changed(c.pane, c.blocked); got != c.want {
			t.Errorf("%d: %s blocked=%v: %v", i, c.pane, c.blocked, got)
		}
	}
}
