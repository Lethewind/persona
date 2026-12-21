package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// Machine monitoring (docs/server/machines.md): system goes out with node.info, metrics every proto.MetricEvery.

func (n *Node) system(ctx context.Context) *proto.System {
	n.sysOnce.Do(func() { n.sys = sysmon.ReadSystem(ctx) })
	s := n.sys
	return &s
}

func (n *Node) sampleMetrics(ctx context.Context) {
	epoch := n.resident.NextMetricsEpoch()
	c := sysmon.NewCollector(ctx)
	defer c.Close()
	// On the tick's boundary, so samples of all machines line up (and a 10-second bucket gets exactly one).
	every := proto.MetricEvery
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Until(time.Now().Truncate(every).Add(every))):
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var took time.Duration
	for i := 1; ; i++ {
		start := time.Now()
		s := c.Sample(start.Round(time.Second))
		if procs, ok := claudeProcessCount(); ok { // nil off Linux: the hub then skips its process cap, never reads zero
			s.ClaudeProcs = &procs
		}
		s.Problems = n.machineProblems(start)      // read again at most every healthEvery (machine_health.go)
		s.Disks = n.machineDisks()                 // the writable disks that read saw, for the hub's free-disk line
		s.RuntimePools = n.runtimes.runtimePools() // the runtimes' worker pools, for the hub's admission gate (#23413)
		took += time.Since(start)
		if i == 30 { // the cost, once per node start (docs/server/machines.md "Overhead")
			n.logger.Printf("metrics: a sample takes %v on average", (took / 30).Round(10*time.Microsecond))
		}
		if n.peer != nil && !n.peer.Lost() {
			_ = n.peer.Notify("metrics", map[string]any{"sample": s, "seq": uint64(i), "conn_epoch": epoch})
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
