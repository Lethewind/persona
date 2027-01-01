package rpc

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/netshape"
	"github.com/nwverse/persona/server/internal/testkit"
)

// A slow link with deep buffers on the way, as a node behind Persona Link has: about 200 KB/s, a 300 ms round trip,
// and 512 KiB the path takes before a writer waits (the sender's socket, Link's WebSocket, the hub's relay). Scaled up
// from the 100 KB/s of #13677 so the test runs in seconds; what matters is the queue ahead of a pong.
var bulkPushLink = netshape.Config{Rate: 200_000, Delay: 150 * time.Millisecond, Queue: 512 << 10}

// bulkPushPeers is a framed pair over bulkPushLink: h asks, n answers and pushes. bulky's answer is large.
func bulkPushPeers(t *testing.T, creditReplies bool, big string) (h, n *Peer) {
	t.Helper()
	a, b := netshape.Pipe(bulkPushLink, bulkPushLink)
	h, n = New("h", a), New("n", b)
	h.EnableLanes(testControl, testBulk)
	n.EnableLanes(testControl, testBulk)
	if creditReplies {
		n.CreditReplies("bulky")
	}
	n.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "bulky" {
			return map[string]string{"data": big}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	serveDuplex(t, h, a, n, b)
	requireOK(t, h.UpgradeLanes(context.Background()))
	return h, n
}

// underway waits until n has written frames of its large lines.
func underway(t *testing.T, n *Peer) {
	t.Helper()
	eventually(t, func() bool {
		st := n.LaneStats()
		return st.Lanes[LaneInteractive].SentFrames+st.Lanes[LaneEvents].SentFrames+st.Lanes[LaneBulk].SentFrames >= 12
	})
}

// pingDuring is how long h's ping takes once start has put about a megabyte on its way from n.
func pingDuring(t *testing.T, h, n *Peer, start func()) time.Duration {
	t.Helper()
	go start()
	underway(t, n) // the large lines are under way
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	requireOK(t, h.Call(ctx, "ping", map[string]any{}, nil))
	return time.Since(began)
}

func TestNotifyBulkLeavesRoomForThePong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		comparePong(t, LaneBulk, "", func(_, n *Peer, credit bool) { sendCatchUp(n, credit) })
	})
}

func sendCatchUp(n *Peer, credit bool) {
	notify := n.NotifyContext
	if credit {
		notify = n.NotifyBulk
	}
	items := strings.Repeat("i", 120_000)
	for range 10 {
		_ = notify(context.Background(), "session.items", map[string]string{"items": items})
	}
}

func TestCreditRepliesLeaveRoomForThePong(t *testing.T) {
	testkit.Slow(t, "pushes megabytes through credit-limited lanes")
	synctest.Test(t, func(t *testing.T) {
		comparePong(t, LaneInteractive, strings.Repeat("r", 1_200_000), func(h, _ *Peer, _ bool) {
			var out map[string]string
			_ = h.Call(context.Background(), "bulky", map[string]any{}, &out)
		})
	})
}

func comparePong(t *testing.T, lane Lane, reply string, send func(*Peer, *Peer, bool)) {
	t.Helper()
	for _, credit := range []bool{false, true} {
		h, n := bulkPushPeers(t, credit && lane == LaneInteractive, reply)
		elapsed := pingDuring(t, h, n, func() { send(h, n, credit) })
		t.Logf("lane %s, credit %t: pong after %s", lane, credit, elapsed)
		if credit {
			require(t, elapsed <= 1500*time.Millisecond, "pong delayed by credited traffic: %s", elapsed)
			require(t, n.LaneStats().Lanes[lane].SentFrames > 0, "expected traffic on %s", lane)
		} else {
			require(t, elapsed >= 2*time.Second, "uncredited control took only %s", elapsed)
		}
	}
}

func TestBulkWithoutLanes(t *testing.T) {
	hc, nc := net.Pipe()
	h, n := New("h", hc), New("n", nc)
	n.CreditReplies("file.chunk")
	require(t, n.creditReplies == nil, "CreditReplies without lanes recorded methods")
	got := make(chan string, 1)
	h.OnEvent = func(event string, params json.RawMessage) { got <- event + string(params) }
	serveDuplex(t, h, hc, n, nc)
	requireOK(t, n.NotifyBulk(context.Background(), "session.items", map[string]int{"a": 1}))
	select {
	case e := <-got:
		require(t, e == `session.items{"a":1}`, "got %s", e)
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
}

func TestCreditReplyPassesBulkPushes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := strings.Repeat("p", 60_000)
		h, n := bulkPushPeers(t, true, page)
		pushed := make(chan struct{})
		go func() {
			defer close(pushed)
			sendCatchUp(n, true)
		}()
		underway(t, n)
		began := time.Now()
		ctx := testTimeout(t, 20*time.Second)
		var out map[string]string
		if err := h.Call(ctx, "bulky", map[string]any{}, &out); err != nil || len(out["data"]) != len(page) {
			t.Fatalf("read: %v after %s", err, time.Since(began))
		}
		took := time.Since(began)
		require(t, !ready(pushed), "the pushes finished first: the test proves nothing")
		t.Logf("a 60 KB read behind 1.2 MB of pushes took %s", took)
		require(t, took <= 2*time.Second, "the read took %s behind the pushes", took)
	})
}
