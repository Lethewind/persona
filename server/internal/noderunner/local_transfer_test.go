package noderunner

import (
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
)

func TestDetachedControllerDeadline(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name           string
		limit, elapsed time.Duration
		want           bool
	}{
		{"ordinary runner", 0, time.Hour, false},
		{"switch gap", time.Minute, time.Second, false},
		{"busy orphan", time.Minute, time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &host{detached: now, detachLimit: tc.limit, stop: make(chan struct{})}
			h.expireDetached(now.Add(tc.elapsed))
			select {
			case <-h.stop:
				if !tc.want {
					t.Fatal("stopped early")
				}
			default:
				if tc.want {
					t.Fatal("busy orphan survived")
				}
			}
		})
	}
}

func TestAttachAndExpiryHaveOneWinner(t *testing.T) {
	for range 50 {
		now := time.Now()
		h := &host{detached: now.Add(-time.Minute), detachLimit: time.Minute, stop: make(chan struct{})}
		c, p := net.Pipe()
		var wg sync.WaitGroup
		var accepted bool
		wg.Go(func() { accepted = h.claimController(c, "next", false, now.Add(-time.Millisecond)) })
		wg.Go(func() { h.expireDetached(now) })
		wg.Wait()
		select {
		case <-h.stop:
			if accepted {
				t.Fatal("attachment acknowledged after timeout")
			}
		default:
			if !accepted {
				t.Fatal("neither attached nor stopped")
			}
		}
		c.Close()
		p.Close()
	}
}

// A busy child keeps working in the gap. Replay starts strictly after the
// controller's last applied output. Losing the second controller with no
// replacement ends even a child that has never declared itself idle.
func TestLocalTransferReplaysOnceAndReapsBusyChild(t *testing.T) {
	t.Parallel()
	m, done, _ := startHostOptions(t, Options{command: []string{os.Args[0], "-test.run=^TestRunnerChild$"}, detachLimit: 2 * time.Second})
	c := dial(t, m, 0)
	send(t, c, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("before\nduring\n")})
	first := next(t, c)
	if string(first.Data) != "before" {
		t.Fatal(first)
	}
	c.Close()
	second := dial(t, m, first.Seq)
	send(t, second, runnerproto.Request{Type: runnerproto.RequestInput, Data: []byte("after\n")})
	for i, want := range []string{"during", "after"} {
		got := next(t, second)
		if got.Seq != first.Seq+uint64(i+1) || string(got.Data) != want {
			t.Fatal(got)
		}
	}
	second.Close()
	waitExit(t, done)
	if (osproc.ProcIdentity{Start: m.ChildStartTime}).StillIs(m.ChildPID) {
		t.Fatal("busy child survived expiry")
	}
}
