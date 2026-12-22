package node

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (n *Node) switchSourcesQuiet() bool {
	if n.codices == nil || n.runtimes == nil || n.state == nil || n.state.isLoading() || n.sessionScope != nil ||
		n.listIncomplete.Load() || !n.canPublishSessionList() || AssistantsBusy() {
		return false
	}
	select {
	case <-n.stateReady:
	default:
		return false
	}
	n.starts.mu.Lock()
	for _, r := range n.starts.m {
		if r.ended.IsZero() {
			n.starts.mu.Unlock()
			return false
		}
	}
	n.starts.mu.Unlock()
	n.mu.Lock()
	quiet := len(n.codexStarting) == 0
	n.mu.Unlock()
	return quiet && n.runtimes.switchPeers() != nil
}

// switchPeers captures the exact runtime authorities. Nil means uncertain.
// A package-only companion owns no sessions but must have no calls in flight.
func (b *runtimeRegistry) switchPeers() map[*runtimeConn]*rpc.Peer {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, turn := range b.agyWork {
		if turn.inFlight != 0 || turn.active {
			return nil
		}
	}
	peers := make(map[*runtimeConn]*rpc.Peer, len(b.conns))
	for _, c := range b.conns {
		c.mu.Lock()
		p := c.peer
		packageOnly := c.updateOnly && !c.ready && len(c.sessions) == 0
		ready := !c.updateOnly && c.ready && c.sessionsListed && c.hello.Caps.CheckIdle && !slices.ContainsFunc(c.sessions, proto.BlocksPlannedSwitch)
		c.mu.Unlock()
		if c.superseded || (!packageOnly && !ready) || p == nil || c.quarantined() || !p.Quiescent() {
			return nil
		}
		if !packageOnly {
			peers[c] = p
		}
	}
	return peers
}

// verifySwitchIdle checks native sources separately from the visible list.
// Neither a filtered display nor a grace-period Codex snapshot can attest idle.
func (n *Node) verifySwitchIdle(ctx context.Context) bool {
	if !n.switchSourcesQuiet() {
		return false
	}
	gen := n.outsideListGen.Load()
	hostsCurrent := func() bool { return len(n.hosts.All()) == 0 }
	if err := n.refreshHostInventoryWithFailures(ctx, true, nil, &hostsCurrent); err != nil && !errors.Is(err, errNoHost) {
		return false
	}
	pass := newCodexListPass()
	rows := n.sessionListIn(ctx, false, pass)
	if ctx.Err() != nil || !hostsCurrent() || n.sessionListIncomplete(pass, false) || len(pass.refreshingHomes) > 0 || len(pass.unavailable) > 0 ||
		slices.ContainsFunc(rows, proto.BlocksPlannedSwitch) {
		return false
	}
	r := n.codices
	r.mu.Lock()
	servers := maps.Clone(r.remotes)
	cfg := cloneCodexConfig(r.config)
	r.mu.Unlock()
	if len(servers) != len(cfg.Servers) {
		return false
	}
	for _, spec := range cfg.Servers {
		c := servers[spec.ID]
		if c == nil || c.spec != spec || ctx.Err() != nil {
			return false
		}
		facts, err := c.observeUpdateThreads(ctx)
		if err != nil {
			return false
		}
		for _, t := range facts.Threads {
			if t.Status != proto.StatusIdle || t.PendingInteractions != 0 || t.BackgroundTerminals != 0 {
				return false
			}
		}
	}
	for _, home := range n.codexRolloutHomes("") {
		if ctx.Err() != nil || n.codexHomeStalled(home) {
			return false
		}
		if !n.codexHomeKnownAbsent(home) && n.codexHomeHasActiveTurn(home) {
			return false
		}
	}
	b := n.runtimes
	peers := b.switchPeers()
	if peers == nil {
		return false
	}
	for _, peer := range peers {
		var reply struct {
			Idle bool `json:"idle"`
		}
		if ctx.Err() != nil || peer.Call(ctx, "runtime.check_idle", struct{}{}, &reply) != nil || !reply.Idle {
			return false
		}
	}
	current := b.switchPeers()
	same := current != nil && maps.Equal(peers, current)
	r.mu.Lock()
	same = same && maps.Equal(servers, r.remotes) && slices.Equal(cfg.Homes, r.config.Homes) && slices.Equal(cfg.Servers, r.config.Servers)
	r.mu.Unlock()
	return same && ctx.Err() == nil && n.outsideListGen.Load() == gen && !n.sessionListIncomplete(pass, false) && n.switchSourcesQuiet() && hostsCurrent()
}
