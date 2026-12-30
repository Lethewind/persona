package termhost

import (
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

type gateCounters struct {
	backlog atomic.Uint64
	refresh atomic.Uint64
}

var processGateCounters gateCounters

func newFrameGateWithCounters(stop <-chan struct{}, send func(host.Frame), counters *gateCounters) *FrameGate {
	return &FrameGate{stop: stop, send: send, counters: counters}
}

// FrameGateBackpressureSample returns the node's lock-free, privacy-free gate
// totals for the existing internal machine-metrics notification.
func FrameGateBackpressureSample() *proto.FrameGateBackpressure {
	return &proto.FrameGateBackpressure{
		BacklogTotal: processGateCounters.backlog.Load(),
		RefreshTotal: processGateCounters.refresh.Load(),
	}
}
