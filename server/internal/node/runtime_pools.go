package node

import (
	"sort"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

// Runtime worker pools (#23413). A runtime that runs its sessions in a bounded pool of workers (the Antigravity
// companion's shared worker pool, capped by PERSONA_AGY_SHARED_MAX) pushes runtime.pools whenever the pool's limit or
// occupancy changes: {"pools": [{"name", "limit", "busy", "waiting"}]}. The node keeps the last report of each
// connection and sends every pool, with the runtime's launchers, in its metrics sample (proto.MetricSample.RuntimePools),
// so the hub's admission gate can hold a start back while the pool is full instead of letting the runtime refuse it.
// A runtime on the socket is offered the push with the "runtime_pools" hello feature; an older node never sees it, and
// a daemon (a runtime the node dials, daemons.go) is not offered it: its workers run on another computer.
//
// The validate-and-bound rule lives in agentexec/runtimereg/pools.go; the JSON wire DTO is that record's alias.

// runtimePoolReport is one pool as a runtime reports it.
type runtimePoolReport = runtimereg.PoolReport

// setPools replaces h's pools with its latest report.
func (h *runtimeConn) setPools(pools []runtimePoolReport) {
	h.mu.Lock()
	h.pools = pools
	h.mu.Unlock()
}

// runtimePools is every connected runtime's last pool report, newest connection first per runtime, with the
// launchers whose starts take a slot from each pool.
func (b *runtimeRegistry) runtimePools() []proto.RuntimePool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	conns := make([]*runtimeConn, 0, len(b.conns))
	for _, h := range b.conns {
		if !h.superseded {
			conns = append(conns, h)
		}
	}
	b.mu.Unlock()
	sort.Slice(conns, func(i, j int) bool { return conns[i].serial > conns[j].serial })
	var out []proto.RuntimePool
	seen := map[string]bool{}
	for _, h := range conns {
		h.mu.Lock()
		pools, runtime, live := h.pools, h.hello.Runtime, h.ready && !h.updateOnly && h.daemon == ""
		h.mu.Unlock()
		if !live || len(pools) == 0 || runtime == "" || seen[runtime] {
			continue
		}
		seen[runtime] = true
		var launchers []string
		for _, l := range h.launcherList() {
			launchers = append(launchers, l.Name)
		}
		for _, p := range pools {
			out = append(out, proto.RuntimePool{Runtime: runtime, Name: p.Name, Launchers: launchers,
				Limit: p.Limit, Busy: p.Busy, Waiting: p.Waiting})
		}
	}
	return out
}
