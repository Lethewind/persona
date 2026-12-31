package node

import (
	"context"
	"errors"
	"strconv"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func processExecPath(pid int) (string, error) { return doctor.ProcessExecPath(pid) }

func updateProcessArgv(pid int) ([]string, error) { return doctor.ProcessArgv(pid) }

// inventoryOwners answers machineops/doctor's complete update read from this node's owners.
type inventoryOwners struct{ n *Node }

func (o inventoryOwners) Identity() (machine, machineUID, version string, epoch uint64) {
	o.n.mu.Lock()
	defer o.n.mu.Unlock()
	return o.n.machineID, o.n.uid, o.n.Version, o.n.panes.View().Epoch()
}

func (o inventoryOwners) State() (records doctor.RetainedRecords, complete, loaded bool) {
	n := o.n
	if n.sessionScope != nil || n.state == nil || n.stateReady == nil || n.state.IsLoading() {
		return nil, false, false
	}
	select {
	case <-n.stateReady:
		loaded = true
	default:
	}
	return n.state, true, loaded
}

func (o inventoryOwners) SubagentDir(id, launcher string) (dir string, byCodex bool) {
	if _, codex := o.n.codexSource(id); codex || launcherAgentType(launcher) == "codex" {
		return "", true
	}
	return subagentlife.Directory(o.n.transcriptPath(id)), false
}

func (o inventoryOwners) Assistants() ([]doctor.InventoryAssistant, string) {
	refs, structure := o.n.Assistants().UpdateSet()
	out := make([]doctor.InventoryAssistant, len(refs))
	for i, ref := range refs {
		out[i] = inventoryAssistant{o.n, ref}
	}
	return out, structure
}

func (o inventoryOwners) Starting() bool {
	o.n.starts.mu.Lock()
	starting := false
	for _, rec := range o.n.starts.m {
		starting = starting || rec.ended.IsZero()
	}
	o.n.starts.mu.Unlock()
	_, codexStarting := o.n.panes.View().Counts()
	return starting || codexStarting > 0
}

// The built-in Orca bridge's sessions are Orca's chats: Orca's own update read covers them (it refuses any,
// hostorca_launch.go), so neither its connection nor the chats it once listed is a runtime of its own.
func (o inventoryOwners) Runtimes(add func(ready, updateOnly, hostRead bool)) (daemons int, ok bool) {
	n := o.n
	if n.runtimes == nil {
		return 0, false
	}
	orcaBridge, orcaRead := n.runtimeHost.orcaBridgeInstance(), n.orcaUpdateRead()
	n.runtimes.mu.Lock()
	for _, c := range n.runtimes.conns {
		c.mu.Lock()
		add(c.ready, c.updateOnly, orcaRead && orcaBridge != "" && c.hello.Runtime == orcaRuntimeID && c.hello.Instance == orcaBridge)
		c.mu.Unlock()
	}
	for _, k := range n.runtimes.known {
		add(true, false, orcaRead && k.runtime == orcaRuntimeID)
	}
	n.runtimes.mu.Unlock()
	if n.runtimeHost != nil {
		n.runtimeHost.dmu.Lock()
		daemons = len(n.runtimeHost.daemons)
		n.runtimeHost.dmu.Unlock()
	}
	return daemons, true
}

func (o inventoryOwners) CodexServers() (proto.CodexConfig, map[string]doctor.InventoryCodexServer, bool) {
	r := o.n.codices
	if r == nil {
		return proto.CodexConfig{}, nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	servers := map[string]doctor.InventoryCodexServer{}
	for id, c := range r.remotes {
		servers[id] = c
	}
	return codexhome.CloneConfig(r.config), servers, true
}

func (o inventoryOwners) Hosts() (hosts []host.Host, settled, configured bool) {
	n := o.n
	n.eng.mu.Lock()
	ready, chosen := n.eng.ready, n.eng.botmux != nil
	n.eng.mu.Unlock()
	if ready != nil && chosen {
		select {
		case <-ready:
			settled = true
		default:
		}
	}
	if n.hosts == nil {
		return nil, settled, false
	}
	return n.hosts.All(), settled, true
}

// inventoryAssistant is one assistant process as the update read asks about it.
type inventoryAssistant struct {
	n   *Node
	ref nodeassistant.Ref
}

func (a inventoryAssistant) Identity() (pid int, alive, ok bool) {
	idn, ok := a.n.Assistants().Read(a.ref)
	return idn.PID, idn.Alive, ok
}

func (a inventoryAssistant) Owned() bool { return ownerOf(a.ref.Process(), a.n) == a.n }

func (a inventoryAssistant) Observe(ctx context.Context) ([]nodeclient.UpdateActivity, string, error) {
	return a.n.ObserveUpdate(ctx, a.ref)
}

func (n *Node) observeUpdateAssistant(ctx context.Context, p *nodeassistant.Process) ([]nodeclient.UpdateActivity, string, error) {
	c := p.Codex()
	if c == nil {
		return nil, "", errors.New("live assistant lacks synchronous background inventory authority")
	}
	key := "owned:" + strconv.Itoa(p.PID())
	reader := &codexRemote{spec: proto.CodexServer{ID: key}, generation: doctor.UpdateDigest([]any{p.PID(), p.StartedWith().Born}), wire: c, ready: true}
	return doctor.ObserveAssistantInventory(ctx, key, c,
		func() (bool, bool) {
			busy, compacting, _, _ := p.Activity()
			return busy, compacting
		}, p.Alive, reader)
}

// Serves says the connection was made for spec.
func (c *codexRemote) Serves(spec proto.CodexServer) bool { return c.spec == spec }

// ObserveUpdateThreads reads the server's loaded threads for an update, past the display cache.
func (c *codexRemote) ObserveUpdateThreads(ctx context.Context) (doctor.UpdateCodexObservation, error) {
	pending := func() (bool, []string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		threads := make([]string, 0, len(c.asks))
		for _, ask := range c.asks {
			threads = append(threads, ask.thread)
		}
		return c.ready, threads
	}
	return doctor.ObserveCodexThreads(ctx, c.spec.ID, c.generation, c.wire.Call, pending)
}
