package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// Machine monitoring (docs/server/machines.md): system goes out with node.info, metrics every proto.MetricEvery.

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
		if procs, ok := hostproc.CountUserProcesses(claude.IsClaudeCmd); ok { // nil off Linux: the hub then skips its process cap, never reads zero
			s.ClaudeProcs = &procs
		}
		s.Problems, s.Disks = n.health.Problems(start, n.home, n.dir, n.logf), n.health.Disks() // local health and writable disks
		s.RuntimePools = n.runtimes.runtimePools()
		s.FrameGateBackpressure = termhost.FrameGateBackpressureSample() // lock-free local terminal totals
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
