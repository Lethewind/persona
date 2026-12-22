package main

import (
	"context"
	"sync/atomic"
	"time"
)

// The hub upgrades an extension automatically, or stops an idle one, only when
// it looks idle: no calls in flight and no open requests. A call's media runs
// in a LiveKit room the hub cannot see, so between the launch request and the
// end of the call avatar2d would look idle, and an upgrade would drop the
// avatar from the room. busy reports the calls in progress with host.busy
// (ext.Hub.Busy) instead. The hub holds a count for 30 minutes, so a count
// above zero is reported again every busyRefresh. Hubs without host.busy
// ignore the event.
var busyRefresh = 5 * time.Minute

type busy struct {
	calls atomic.Int64
	kick  chan struct{}
}

func newBusy() *busy { return &busy{kick: make(chan struct{}, 1)} }

// add records a call starting (+1) or ending (-1) and wakes the reporter. A
// nil busy (the standalone serve command, tests) records nothing.
func (b *busy) add(delta int64) {
	if b == nil {
		return
	}
	b.calls.Add(delta)
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// run reports the number of calls through report until ctx ends: after each
// change, and again every busyRefresh while it is above zero. A report that
// fails is sent again at the next tick. Changes that cancel out before the
// reporter wakes are not reported.
func (b *busy) run(ctx context.Context, report func(int) error) {
	tick := time.NewTicker(busyRefresh)
	defer tick.Stop()
	last := 0 // the hub counts a new run as not busy
	for {
		refresh := false
		select {
		case <-ctx.Done():
			return
		case <-b.kick:
		case <-tick.C:
			refresh = true
		}
		n := int(max(b.calls.Load(), 0))
		if n == last && (n == 0 || !refresh) {
			continue
		}
		if report(n) != nil {
			last = -1
			continue
		}
		last = n
	}
}
