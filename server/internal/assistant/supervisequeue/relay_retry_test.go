package supervisequeue

import (
	"testing"
	"time"
)

func TestRelayRetryDelay(t *testing.T) {
	const gap = 30 * time.Second
	var permanent map[string]int
	var delay time.Duration
	for i, seconds := range []time.Duration{30, 60, 120, 240, 480, 960, 1800, 1800} {
		var fails int
		delay, fails = RelayRetryDelay(&permanent, "msg", FailureLocal, false, gap, delay)
		if delay != seconds*time.Second || fails != 0 || len(permanent) != 0 {
			t.Fatalf("local retry %d: delay %v, permanent failures %d", i+1, delay, fails)
		}
	}
	if d, n := RelayRetryDelay(&permanent, "msg", FailureLocal, true, gap, delay); d != gap || n != 1 {
		t.Fatalf("first permanent failure after local retries: delay %v, count %d", d, n)
	}
	if d, n := RelayRetryDelay(&permanent, "msg", FailureLocal, false, gap, gap); d != gap || n != 0 || len(permanent) != 0 {
		t.Fatalf("switch to local failure: delay %v, count %d", d, n)
	}
	if d, _ := RelayRetryDelay(&permanent, "msg", FailureBusy, false, gap, delay); d != 0 {
		t.Fatalf("busy inherited a local delay of %v", d)
	}
}
