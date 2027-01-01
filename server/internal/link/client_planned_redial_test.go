package link

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

func TestPlannedRedialStaysWithinItsJitter(t *testing.T) {
	for range 1000 {
		if d := plannedRedial(); d < 0 || d > plannedRedialJitter {
			t.Fatalf("planned redial waits %s, want within [0, %s]", d, plannedRedialJitter)
		}
	}
}

func TestPlannedStopIsOnlyTheHubGoingAway(t *testing.T) {
	going := websocket.CloseError{Code: websocket.StatusGoingAway, Reason: "hub stopping"}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{going, true},
		{fmt.Errorf("read: %w", going), true},
		{websocket.CloseError{Code: websocket.StatusInternalError}, false},
		{websocket.CloseError{Code: CloseReplaced}, false},
		{errors.New("connection reset by peer"), false},
		{nil, false},
	} {
		if got := plannedStop(tc.err); got != tc.want {
			t.Errorf("plannedStop(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// A hub that closes the link with 1001 (a planned restart or slot switch, hub/restart.go) is dialed again within
// plannedRedialJitter every time, however often it happens: the backoff starts over each time instead of growing to
// 1 s, 2 s, 4 s. A link that broke any other way still backs off.
func TestLinkRedialsAtOnceAfterThePlannedStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv, links := pairingHub(t, endpointsOf, nil)
		ch := runAgainst(t, srv, "jd_x", Options{})
		l := nextLink(t, links, 10*time.Second)
		for i := range 3 {
			waitFor(t, ch, func(s Status) bool { return s.State == "connected" })
			_ = l.conn.Close(websocket.StatusGoingAway, "hub stopping")
			closed := time.Now()
			waiting := waitFor(t, ch, func(s Status) bool { return s.State == "waiting" })
			if waiting.Retry == nil || waiting.Retry.Sub(closed) > plannedRedialJitter+100*time.Millisecond {
				t.Fatalf("planned stop %d: next attempt at %v, want within %s of the close", i, waiting.Retry, plannedRedialJitter)
			}
			l = nextLink(t, links, 2*time.Second)
		}

		// Any other close keeps the backoff: the first wait is at least half a second.
		waitFor(t, ch, func(s Status) bool { return s.State == "connected" })
		_ = l.conn.Close(websocket.StatusInternalError, "broken")
		closed := time.Now()
		waiting := waitFor(t, ch, func(s Status) bool { return s.State == "waiting" })
		if waiting.Retry == nil || waiting.Retry.Sub(closed) < 400*time.Millisecond {
			t.Fatalf("an abnormal close redials at %v, want the backoff (>= 500 ms)", waiting.Retry)
		}
	})
}
